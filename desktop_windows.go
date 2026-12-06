//go:build windows

package main

import (
	"errors"

	webview2 "github.com/jchv/go-webview2"
)

type webviewUI struct{ w webview2.WebView }

func (u *webviewUI) Run() { u.w.Run() }

func (u *webviewUI) Terminate() {
	if u.w != nil {
		u.w.Terminate()
	}
}

func desktopSupported() bool { return true }

// newDesktopUI 创建 WebView2 原生窗口。失败时由调用方回落到浏览器。
func newDesktopUI(url, title string, iconID uint, dataPath string) (desktopUI, error) {
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		DataPath:  dataPath,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  1360,
			Height: 920,
			IconId: iconID,
			Center: true,
		},
	})
	if w == nil {
		return nil, errors.New("WebView2 初始化失败（可能未安装 WebView2 运行时）")
	}
	w.Navigate(url)
	return &webviewUI{w: w}, nil
}
