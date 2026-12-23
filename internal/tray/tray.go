package tray

import (
	"os/exec"
	"runtime"

	"fyne.io/systray"
)

type Actions struct {
	AdminURL        string
	PublicAddr      string
	IsAutoPlay      func() bool
	ToggleAutoPlay  func() bool
	AutoPlayUpdates <-chan bool
	SkipPlayback    func()
	StopPlayback    func()
	OnQuit          func()
}

// Run blocks on the OS main thread and displays the system tray icon until Quit is selected.
func Run(act Actions) {
	systray.Run(func() {
		systray.SetIcon(generateSpeakerICO())
		systray.SetTitle("TTS Adapter")
		systray.SetTooltip("TTS Adapter (" + act.PublicAddr + ")")

		mOpen := systray.AddMenuItem("管理画面を開く", "ブラウザで管理画面を開きます")
		systray.AddSeparator()

		autoTitle := func(on bool) string {
			if on {
				return "自動再生: ON（クリックでOFF）"
			}
			return "自動再生: OFF（クリックでON）"
		}
		mAuto := systray.AddMenuItem(autoTitle(act.IsAutoPlay()), "受信音声の自動再生を切り替え")
		mSkip := systray.AddMenuItem("現在の再生をスキップ", "現在再生中の音声をスキップします")
		mStop := systray.AddMenuItem("再生をすべて停止", "再生中と待機キューをすべてクリアします")
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("終了", "TTS Adapterを終了します")

		go func() {
			for {
				select {
				case <-mOpen.ClickedCh:
					OpenBrowser(act.AdminURL)
				case <-mAuto.ClickedCh:
					next := act.ToggleAutoPlay()
					mAuto.SetTitle(autoTitle(next))
				case on, ok := <-act.AutoPlayUpdates:
					if !ok {
						act.AutoPlayUpdates = nil
						continue
					}
					mAuto.SetTitle(autoTitle(on))
				case <-mSkip.ClickedCh:
					act.SkipPlayback()
				case <-mStop.ClickedCh:
					act.StopPlayback()
				case <-mQuit.ClickedCh:
					systray.Quit()
					return
				}
			}
		}()
	}, func() {
		if act.OnQuit != nil {
			act.OnQuit()
		}
	})
}

// OpenBrowser opens the given URL in the default browser.
func OpenBrowser(url string) {
	if runtime.GOOS == "windows" {
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	}
}
