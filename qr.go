package main

import (
	"encoding/base64"
	"fmt"
	"net/http"

	qrcode "github.com/skip2/go-qrcode"
)

// handleQR 生成二维码 PNG（data URL），用于补币弹窗展示收款地址。
func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Text string `json:"text"`
		Size int    `json:"size"`
	}
	if err := s.body(r, &b); err != nil {
		s.fail(w, 400, err)
		return
	}
	size := b.Size
	if size < 128 || size > 1024 {
		size = 320
	}
	if b.Text == "" {
		s.fail(w, 400, fmt.Errorf("缺少内容"))
		return
	}
	png, err := qrcode.Encode(b.Text, qrcode.Medium, size)
	if err != nil {
		s.fail(w, 500, err)
		return
	}
	s.writeJSON(w, 200, map[string]any{
		"png": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
	})
}
