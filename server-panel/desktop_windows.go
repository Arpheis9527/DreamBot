//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"

	webview2 "github.com/jchv/go-webview2"
)

func desktopSupported() bool { return true }

// runWindow 创建 WebView2 原生窗口。窗口创建期间 go-webview2 在某些环境会 panic
// （例如 WebView2 控制器创建失败），这里 recover 成错误，交给调用方回退浏览器。
func runWindow(url, title, dataPath string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("WebView2 初始化异常：%v", r)
		}
	}()
	if err := os.MkdirAll(dataPath, 0700); err != nil {
		return fmt.Errorf("创建 WebView2 数据目录失败：%w", err)
	}
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		DataPath:  dataPath,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  1240,
			Height: 920,
			IconId: 1, // 与 DreamBot 相同的图标资源（rsrc_windows_amd64.syso）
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
