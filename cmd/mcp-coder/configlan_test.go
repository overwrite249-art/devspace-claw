package main

import (
	"strconv"
	"strings"
	"testing"

	"mcp_coder/internal/config"
)

// chat.lan, chat.lanPort and chat.lanTLS (TODO #1001): on/off, a port that is
// not the server's own, defaults off / port + 1 / TLS on.
func TestTheLANChatSettings(t *testing.T) {
	get := func(key string) setting {
		s, ok := findSetting(key)
		if !ok {
			t.Fatalf("no %s setting", key)
		}
		return s
	}
	cfg := config.DefaultConfig()
	lan, port, tls := get("chat.lan"), get("chat.lanPort"), get("chat.lanTLS")
	if lan.show(cfg) != "off" || tls.show(cfg) != "on" || !strings.Contains(port.show(cfg), "+ 1") {
		t.Errorf("defaults: lan %q, port %q, tls %q", lan.show(cfg), port.show(cfg), tls.show(cfg))
	}
	for _, c := range []struct {
		s     setting
		value string
		ok    bool
	}{
		{lan, "on", true}, {lan, "OFF", true}, {lan, "yes", false},
		{tls, "off", true}, {tls, "on", true}, {tls, "plain", false},
		{port, "8123", true}, {port, "0", false}, {port, "65536", false}, {port, "x", false}, {port, strconv.Itoa(cfg.Port), false},
	} {
		if err := c.s.parse(cfg, c.value); (err == nil) != c.ok {
			t.Errorf("%s = %q: err %v, want ok %v", c.s.key, c.value, err, c.ok)
		}
	}
	_ = lan.parse(cfg, "on")
	_ = tls.parse(cfg, "off")
	_ = port.parse(cfg, "8123")
	if cfg.ChatLAN != "on" || cfg.ChatLANTLS != "off" || cfg.ChatLANPort != 8123 || port.show(cfg) != "8123" {
		t.Errorf("stored: %q %q %d", cfg.ChatLAN, cfg.ChatLANTLS, cfg.ChatLANPort)
	}
	for _, s := range []setting{lan, port, tls} {
		if !s.live {
			t.Errorf("%s is not live", s.key)
		}
		s.reset(cfg)
	}
	if cfg.ChatLAN != "" || cfg.ChatLANTLS != "" || cfg.ChatLANPort != 0 {
		t.Errorf("after reset: %q %q %d", cfg.ChatLAN, cfg.ChatLANTLS, cfg.ChatLANPort)
	}
}
