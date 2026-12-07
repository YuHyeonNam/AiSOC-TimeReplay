//go:build windows && !nativeui

package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	webview "github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
)

func runWindow(a *app) error {
	version, err := webviewloader.GetInstalledVersion()
	if err != nil {
		return fmt.Errorf("Microsoft Edge WebView2 Runtime을 확인하세요: %w", err)
	}
	if version == "" {
		return fmt.Errorf("Microsoft Edge WebView2 Runtime이 필요합니다")
	}
	profile := filepath.Join(a.root, "webview")
	if err := os.MkdirAll(profile, 0700); err != nil {
		return fmt.Errorf("WebView2 데이터 폴더를 열 수 없습니다. %s\n%w", profile, err)
	}
	// The WebView2 library can exit during initialization. Persist its
	// diagnostics because a GUI executable has no visible stderr.
	if file, err := os.OpenFile(filepath.Join(a.root, "webview-startup.log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600); err == nil {
		previous := log.Writer()
		log.SetOutput(file)
		defer func() {
			log.SetOutput(previous)
			file.Close()
		}()
		log.Printf("WebView2 Runtime %s", version)
	}
	view := webview.NewWithOptions(webview.WebViewOptions{
		DataPath:      profile,
		AutoFocus:     true,
		WindowOptions: webview.WindowOptions{Title: "Time Replay", Width: 1280, Height: 900, Center: true},
	})
	if view == nil {
		return fmt.Errorf("Time Replay 창을 열 수 없습니다. 진단 기록을 확인하세요.\n%s", filepath.Join(a.root, "webview-startup.log"))
	}
	defer view.Destroy()
	var closing atomic.Bool
	defer closing.Store(true)
	slots := make(chan struct{}, 12)
	if err := view.Bind("timeReplayRequest", func(id int, key, method, target string, headers map[string]string, body string, binary bool) bool {
		select {
		case slots <- struct{}{}:
		default:
			return false
		}
		// WebView2 runs bound callbacks on the window thread. Keep network,
		// filesystem and replay work off that thread.
		go func() {
			defer func() { <-slots }()
			reply, err := a.desktopRequest(key, method, target, headers, body, binary)
			message := ""
			if err != nil {
				message = err.Error()
			}
			payload, _ := json.Marshal([]any{id, reply, message})
			if !closing.Load() {
				view.Dispatch(func() {
					if !closing.Load() {
						view.Eval("window.timeReplayResponse?.(..." + string(payload) + ")")
					}
				})
			}
		}()
		return true
	}); err != nil {
		return err
	}
	page := strings.Replace(html, "<script>", "<script>"+desktopBridge+"</script><script>", 1)
	view.SetHtml(strings.ReplaceAll(page, "__NONCE__", a.nonce))
	view.Run()
	return nil
}
