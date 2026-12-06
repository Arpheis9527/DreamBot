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

// notifyf 带日志的通知：失败不影响主流程。
func (s *Server) notifyf(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	s.st.Logf("ok", "通知：%s", text)
	go notifyTelegram("DreamBot " + Mainnet.Label + "\n" + text)
}
