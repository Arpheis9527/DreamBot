//go:build windows

package main

import (
	"errors"

	webview2 "github.com/jchv/go-webview2"
)

func desktopSupported() bool { return true }

func runWindow(url, title, dataPath string) error {
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		DataPath:  dataPath,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  1240,
			Height: 920,
			Center: true,
		},
	})
	if w == nil {
		return errors.New("WebView2 初始化失败（可能没装 WebView2 运行时）")
	}
	w.Navigate(url)
	w.Run()
	return nil
}
