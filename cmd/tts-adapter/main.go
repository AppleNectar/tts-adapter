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
	"tts-adapter/internal/embedded"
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

	emb, err := embedded.NewManager(cfg.DataDir, broker)
	if err != nil {
		log.Fatalf("failed to init embedded engine manager: %v", err)
	}

	pm, err := pipeline.NewManager(st, ic, emb, broker)
	if err != nil {
		log.Fatalf("failed to init pipeline: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pm.Start(ctx)

	srvs := server.New(cfg.PublicAddr, cfg.AdminAddr, st, ic, emb, pm, broker)
	if err := srvs.Start(); err != nil {
		log.Fatalf("failed to start servers: %v", err)
	}
	srvs.StartExternal(ctx)

	// Auto-start embedded engine in the background if configured and model is already cached locally.
	if initSettings, err := st.GetSettings(); err == nil &&
		initSettings.BackendMode == store.BackendModeEmbedded &&
		initSettings.EmbeddedAutoStart &&
		embedded.IsModelDownloaded(emb.ModelsDir(), initSettings.DefaultModel) {
		go func(s store.Settings) {
			opts := embedded.StartOptions{
				Model:        s.DefaultModel,
				Threads:      s.EmbeddedThreads,
				Precision:    s.EmbeddedPrecision,
				LowMemory:    s.EmbeddedLowMemory,
				CodecDecoder: s.EmbeddedCodecDecoder,
			}
			if err := emb.Start(ctx, opts); err != nil {
				log.Printf("[main] embedded auto-start failed: %v", err)
			}
		}(initSettings)
	}

	if cfg.OpenUI {
		tray.OpenBrowser(srvs.AdminURL())
	}

	shutdown := func() {
		log.Printf("[main] shutting down...")
		cancel()
		emb.Shutdown()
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
