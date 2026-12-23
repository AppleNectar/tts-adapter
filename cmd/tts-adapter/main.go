package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"tts-adapter/internal/config"
	"tts-adapter/internal/events"
	"tts-adapter/internal/irodori"
	"tts-adapter/internal/pipeline"
	"tts-adapter/internal/server"
	"tts-adapter/internal/store"
	"tts-adapter/internal/tray"
)

var version = "dev"

func main() {
	cfg := config.Parse()
	if cfg.ShowVersion {
		fmt.Printf("tts-adapter %s\n", version)
		return
	}

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		log.Fatalf("failed to open store: %v", err)
	}
	defer st.Close()

	broker := events.NewBroker()
	ic := irodori.NewClient()

	pm, err := pipeline.NewManager(st, ic, broker)
	if err != nil {
		log.Fatalf("failed to init pipeline: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pm.Start(ctx)

	srvs := server.New(cfg.PublicAddr, cfg.AdminAddr, st, ic, pm, broker)
	if err := srvs.Start(); err != nil {
		log.Fatalf("failed to start servers: %v", err)
	}

	if cfg.OpenUI {
		tray.OpenBrowser(srvs.AdminURL())
	}

	shutdown := func() {
		log.Printf("[main] shutting down...")
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		srvs.Shutdown(shutCtx)
		pm.Player().Close()
	}

	if cfg.NoTray {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		<-sigCh
		shutdown()
		return
	}

	autoPlayCh := make(chan bool, 8)
	eventCh, unsubEvents := broker.Subscribe()
	go func() {
		defer unsubEvents()
		defer close(autoPlayCh)
		for {
			select {
			case <-ctx.Done():
				return
			case raw, ok := <-eventCh:
				if !ok {
					return
				}
				var ev struct {
					Type    string `json:"type"`
					Payload struct {
						AutoPlay bool `json:"auto_play"`
					} `json:"payload"`
				}
				if json.Unmarshal(raw, &ev) == nil && ev.Type == "settings_updated" {
					select {
					case autoPlayCh <- ev.Payload.AutoPlay:
					default:
					}
				}
			}
		}
	}()

	tray.Run(tray.Actions{
		AdminURL:        srvs.AdminURL(),
		PublicAddr:      srvs.PublicAddr(),
		AutoPlayUpdates: autoPlayCh,
		IsAutoPlay: func() bool {
			s, err := st.GetSettings()
			if err != nil {
				return true
			}
			return s.AutoPlay
		},
		ToggleAutoPlay: func() bool {
			s, err := st.GetSettings()
			if err != nil {
				return true
			}
			s.AutoPlay = !s.AutoPlay
			saved, err := st.SaveSettings(s)
			if err == nil {
				broker.Publish("settings_updated", saved)
				return saved.AutoPlay
			}
			return s.AutoPlay
		},
		SkipPlayback: func() {
			pm.Player().Skip()
		},
		StopPlayback: func() {
			pm.Player().StopAll()
		},
		OnQuit: shutdown,
	})
}
