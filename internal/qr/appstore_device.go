package qr

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

type appstoreDevice struct {
	GUID    string
	Qimei36 string
}

type appstoreDialOptions struct {
	ProxyValue     string
	FallbackDirect bool
	Timeout        time.Duration
}

func normalizeAppstoreGUID(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "")
	if s == "" {
		return "", fmt.Errorf("设备 guid 为空")
	}
	if len(s) != 32 {
		return "", fmt.Errorf("设备 guid 长度应为 32 位十六进制，实为 %d 位", len(s))
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", fmt.Errorf("设备 guid 不是十六进制")
	}
	return s, nil
}

func normalizeAppstoreQimei36(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) != 36 {
		return ""
	}
	if _, err := hex.DecodeString(s); err != nil {
		return ""
	}
	return s
}

func newAppstoreGUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:]), nil
}

// resolveAppstoreDevice 为当前会话分配或复用设备 guid 与 qimei36。
//
// 这里只负责生成/校验设备标识，不再发起一次性 ping：应用宝 pcyyb_oauth
// 回调要求该 guid 对应的 wss subscribe 连接在回调期间持续在线，常驻连接由
// 会话或快捷登录通过 subscribe 订阅中心（appstore_subscribe.go）持有。
func resolveAppstoreDevice(ctx context.Context, boundGUID, boundQimei string) (appstoreDevice, error) {
	if err := ctx.Err(); err != nil {
		return appstoreDevice{}, err
	}
	var guid string
	var err error
	if strings.TrimSpace(boundGUID) != "" {
		guid, err = normalizeAppstoreGUID(boundGUID)
		if err != nil {
			return appstoreDevice{}, err
		}
	} else {
		guid, err = newAppstoreGUID()
		if err != nil {
			return appstoreDevice{}, fmt.Errorf("生成设备 guid 失败: %w", err)
		}
	}
	qimei := normalizeAppstoreQimei36(boundQimei)
	if qimei == "" {
		qimei, err = randomHex(18)
		if err != nil {
			return appstoreDevice{}, fmt.Errorf("生成设备 qimei36 失败: %w", err)
		}
	}
	return appstoreDevice{GUID: guid, Qimei36: qimei}, nil
}
