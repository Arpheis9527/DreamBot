package main

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed all:public
var embeddedUI embed.FS

func uiHandler() http.Handler {
	sub, err := fs.Sub(embeddedUI, "public")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(sub))
	// 界面文件一律不缓存：升级 exe 后刷新页面就能拿到新按钮，避免 WebView2 用旧缓存。
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
		w.Header().Set("Pragma", "no-cache")
		files.ServeHTTP(w, r)
	})
}
