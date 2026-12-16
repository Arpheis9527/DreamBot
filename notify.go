package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// notifyTelegram 发一条 Telegram 消息；没配置就静默跳过。
// 配置来自环境变量（systemd EnvironmentFile）：DREAMBOT_TG_TOKEN / DREAMBOT_TG_CHAT
func notifyTelegram(text string) {
	token := strings.TrimSpace(os.Getenv("DREAMBOT_TG_TOKEN"))
	chat := strings.TrimSpace(os.Getenv("DREAMBOT_TG_CHAT"))
	if token == "" || chat == "" {
		return
	}
	body, _ := json.Marshal(map[string]string{"chat_id": chat, "text": text, "disable_web_page_preview": "true"})
	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", token)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return
	}
	defer resp.Body.Close()
}

// notifyDeBox 发一条 DeBox 群消息；环境变量 DREAMBOT_DEBOX_KEY / DREAMBOT_DEBOX_GROUP。
func notifyDeBox(text string) {
	key := strings.TrimSpace(os.Getenv("DREAMBOT_DEBOX_KEY"))
	group := strings.TrimSpace(os.Getenv("DREAMBOT_DEBOX_GROUP"))
	if key == "" || group == "" {
		return
	}
	if len(text) > 3500 {
		text = text[:3500]
	}
	body, _ := json.Marshal(map[string]any{"chat_id": group, "chat_type": "group", "content": text})
	req, err := http.NewRequest("POST", "https://open.debox.pro/openapi/bot/sendMessage", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-KEY", key)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
}

// notifyf 带日志的通知：失败不影响主流程（Telegram + DeBox，配了哪个发哪个）。
func (s *Server) notifyf(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	s.st.Logf("ok", "通知：%s", text)
	go func() {
		msg := "DreamBot " + Mainnet.Label + "\n" + text
		notifyTelegram(msg)
		notifyDeBox(msg)
	}()
}
