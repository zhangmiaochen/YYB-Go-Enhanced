package qr

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"yyb_go/internal/protocol"
)

// 应用宝（Appstore/Androws）扫码回调校验：
//
//	pcyyb_oauth 回调要求「该 guid 注册的 wss subscribe 连接仍在线」。
//	官方 PC 客户端在扫码前连上 wss://yybadaccessuse.3g.qq.com/pcyyb/subscribe，
//	发送 {"guid":..., "type":1, "qimei36":...}，收到 {"Ret":0,"Msg":"ok"} 后
//	保持长连接；连接一断，回调立刻返回 403。
//
// 因此这里维护按 guid 复用的长连接订阅：会话/快捷登录持有引用期间保持在线，
// 断线自动重连并重发订阅帧，回调完成或会话过期后释放。
const (
	appstoreSubscribeURL          = "wss://yybadaccessuse.3g.qq.com/pcyyb/subscribe"
	appstoreSubscribeTimeout      = 15 * time.Second
	appstoreSubscribePingInterval = 20 * time.Second
	appstoreSubscribeReleaseGrace = 1 * time.Second
	websocketGUID                 = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xa
)

type appstoreSubscribeFrame struct {
	GUID    string `json:"guid"`
	Type    int    `json:"type"`
	Qimei36 string `json:"qimei36"`
}

type appstoreSubscribeAck struct {
	Ret *int   `json:"Ret"`
	Msg string `json:"Msg"`
}

var (
	appstoreSubscribeURLVar    = appstoreSubscribeURL
	appstoreSubscribeTLSConfig *tls.Config
	// acquireAppstoreSubscriptionFn 供测试替换，避免单测访问真实网关。
	acquireAppstoreSubscriptionFn = acquireAppstoreSubscription
)

var errAppstoreSubscriptionClosed = errors.New("应用宝设备订阅已关闭")

type appstoreSubscription struct {
	guid    string
	qimei36 string
	opts    appstoreDialOptions

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	online  bool
	lastErr error
	changed chan struct{}
	conn    net.Conn

	// 以下字段由 appstoreHub.mu 保护。
	refs       int
	closeTimer *time.Timer
}

type appstoreSubscriptionHub struct {
	mu   sync.Mutex
	subs map[string]*appstoreSubscription
}

var appstoreSubscriptions = &appstoreSubscriptionHub{subs: map[string]*appstoreSubscription{}}

// acquireAppstoreSubscription 取得（必要时新建）某 guid 的常驻 subscribe 连接，
// 并等待服务端返回 ack 确认在线后再返回。调用方用完后必须调用 Release。
func acquireAppstoreSubscription(ctx context.Context, guid, qimei36 string, opts appstoreDialOptions) (*appstoreSubscription, error) {
	return appstoreSubscriptions.acquire(ctx, guid, qimei36, opts)
}

func (h *appstoreSubscriptionHub) acquire(ctx context.Context, guid, qimei36 string, opts appstoreDialOptions) (*appstoreSubscription, error) {
	normGUID, err := normalizeAppstoreGUID(guid)
	if err != nil {
		return nil, err
	}
	qimei := normalizeAppstoreQimei36(qimei36)
	if qimei == "" {
		qimei, err = randomHex(18)
		if err != nil {
			return nil, fmt.Errorf("生成设备 qimei36 失败: %w", err)
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	h.mu.Lock()
	s := h.subs[normGUID]
	if s != nil && s.closeTimer != nil {
		s.closeTimer.Stop()
		s.closeTimer = nil
	}
	if s == nil {
		sctx, cancel := context.WithCancel(context.Background())
		s = &appstoreSubscription{
			guid:    normGUID,
			qimei36: qimei,
			opts:    opts,
			ctx:     sctx,
			cancel:  cancel,
			changed: make(chan struct{}),
		}
		h.subs[normGUID] = s
		go s.run()
	}
	s.refs++
	h.mu.Unlock()

	if err := s.waitOnline(ctx, appstoreSubscribeWaitTimeout(opts)); err != nil {
		h.release(s)
		return nil, err
	}
	return s, nil
}

func appstoreSubscribeWaitTimeout(opts appstoreDialOptions) time.Duration {
	if opts.Timeout > 0 {
		return opts.Timeout
	}
	return appstoreSubscribeTimeout
}

func (h *appstoreSubscriptionHub) release(s *appstoreSubscription) {
	if s == nil {
		return
	}
	h.mu.Lock()
	if h.subs[s.guid] != s {
		// 测试替身或已被替换的订阅，不参与引用计数。
		h.mu.Unlock()
		return
	}
	s.refs--
	if s.refs > 0 {
		h.mu.Unlock()
		return
	}
	if s.closeTimer == nil {
		s.closeTimer = time.AfterFunc(appstoreSubscribeReleaseGrace, func() {
			h.mu.Lock()
			if s.refs > 0 || h.subs[s.guid] != s {
				h.mu.Unlock()
				return
			}
			delete(h.subs, s.guid)
			s.closeTimer = nil
			h.mu.Unlock()
			s.stop()
		})
	}
	h.mu.Unlock()
}

// Release 释放一次引用；引用归零后宽限片刻关闭长连接。
func (s *appstoreSubscription) Release() {
	if s == nil {
		return
	}
	appstoreSubscriptions.release(s)
}

func (s *appstoreSubscription) stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Lock()
	if s.conn != nil {
		_ = s.conn.Close()
	}
	wasOnline := s.online
	s.online = false
	if wasOnline {
		s.broadcastLocked()
	}
	s.mu.Unlock()
}

// Online 返回底层 subscribe 连接当前是否已收到 ack 并保持在线。
func (s *appstoreSubscription) Online() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.online
}

func (s *appstoreSubscription) broadcastLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *appstoreSubscription) markOnline() {
	s.mu.Lock()
	s.online = true
	s.lastErr = nil
	s.broadcastLocked()
	s.mu.Unlock()
}

func (s *appstoreSubscription) markOffline(err error) {
	s.mu.Lock()
	changed := s.online || s.lastErr != err
	s.online = false
	if err != nil {
		s.lastErr = err
	}
	if changed {
		s.broadcastLocked()
	}
	s.mu.Unlock()
}

// waitOnline 等待当前连接真正在线（已 ack）。断线重连期间会继续等待。
func (s *appstoreSubscription) waitOnline(ctx context.Context, timeout time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = appstoreSubscribeTimeout
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		s.mu.Lock()
		if s.online {
			s.mu.Unlock()
			return nil
		}
		if s.ctx != nil && s.ctx.Err() != nil {
			s.mu.Unlock()
			return errAppstoreSubscriptionClosed
		}
		ch := s.changed
		lastErr := s.lastErr
		s.mu.Unlock()
		select {
		case <-ch:
		case <-tctx.Done():
			if lastErr != nil {
				return fmt.Errorf("应用宝设备订阅连接失败: %w", lastErr)
			}
			return fmt.Errorf("应用宝设备订阅连接超时: %w", tctx.Err())
		}
	}
}

func (s *appstoreSubscription) run() {
	backoff := 100 * time.Millisecond
	for {
		if s.ctx.Err() != nil {
			return
		}
		onlineAt, err := s.connectOnce()
		s.markOffline(err)
		if s.ctx.Err() != nil {
			return
		}
		if !onlineAt.IsZero() && time.Since(onlineAt) > 3*time.Second {
			backoff = 100 * time.Millisecond
		}
		timer := time.NewTimer(backoff)
		select {
		case <-timer.C:
		case <-s.ctx.Done():
			timer.Stop()
			return
		}
		backoff *= 2
		if backoff > 2*time.Second {
			backoff = 2 * time.Second
		}
	}
}

func (s *appstoreSubscription) connectOnce() (time.Time, error) {
	timeout := appstoreSubscribeWaitTimeout(s.opts)
	w, err := dialAppstoreSubscribeWS(s.ctx, s.opts, timeout)
	if err != nil {
		return time.Time{}, err
	}
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		_ = w.Close()
		return time.Time{}, errAppstoreSubscriptionClosed
	}
	s.conn = w.conn
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.conn == w.conn {
			s.conn = nil
		}
		s.mu.Unlock()
		_ = w.Close()
	}()

	payload, err := json.Marshal(appstoreSubscribeFrame{GUID: s.guid, Type: 1, Qimei36: s.qimei36})
	if err != nil {
		return time.Time{}, err
	}
	if err := w.writeFrame(wsOpText, payload, timeout); err != nil {
		return time.Time{}, fmt.Errorf("发送应用宝订阅帧失败: %w", err)
	}
	if err := s.waitAck(w, timeout); err != nil {
		return time.Time{}, err
	}

	onlineAt := time.Now()
	s.markOnline()
	return onlineAt, s.serve(w)
}

func (s *appstoreSubscription) waitAck(w *appstoreWSConn, timeout time.Duration) error {
	_ = w.conn.SetReadDeadline(time.Now().Add(timeout))
	defer func() { _ = w.conn.SetReadDeadline(time.Time{}) }()
	for {
		op, payload, err := w.readFrame()
		if err != nil {
			return fmt.Errorf("等待应用宝订阅确认失败: %w", err)
		}
		switch op {
		case wsOpText, wsOpBinary:
			var ack appstoreSubscribeAck
			if json.Unmarshal(payload, &ack) == nil && ack.Ret != nil {
				if *ack.Ret != 0 {
					return fmt.Errorf("应用宝订阅被拒绝: Ret=%d Msg=%s", *ack.Ret, ack.Msg)
				}
				return nil
			}
		case wsOpPing:
			if err := w.writeFrame(wsOpPong, payload, timeout); err != nil {
				return err
			}
		case wsOpClose:
			return fmt.Errorf("应用宝订阅连接被服务端关闭")
		}
	}
}

type appstoreWSFrame struct {
	op      byte
	payload []byte
}

func (s *appstoreSubscription) serve(w *appstoreWSConn) error {
	frames := make(chan appstoreWSFrame, 8)
	errCh := make(chan error, 1)
	readCtx, cancelRead := context.WithCancel(s.ctx)
	defer cancelRead()
	go func() {
		for {
			op, payload, err := w.readFrame()
			if err != nil {
				select {
				case errCh <- err:
				default:
				}
				return
			}
			select {
			case frames <- appstoreWSFrame{op: op, payload: payload}:
			case <-readCtx.Done():
				return
			}
		}
	}()

	ticker := time.NewTicker(appstoreSubscribePingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case err := <-errCh:
			return err
		case f := <-frames:
			switch f.op {
			case wsOpPing:
				if err := w.writeFrame(wsOpPong, f.payload, 10*time.Second); err != nil {
					return err
				}
			case wsOpClose:
				return fmt.Errorf("应用宝订阅连接被服务端关闭")
			}
		case <-ticker.C:
			if err := w.writeFrame(wsOpPing, []byte("keepalive"), 10*time.Second); err != nil {
				return err
			}
		}
	}
}

type appstoreWSConn struct {
	conn net.Conn
	br   *bufio.Reader
}

func (w *appstoreWSConn) Close() error { return w.conn.Close() }

func dialAppstoreSubscribeWS(ctx context.Context, opts appstoreDialOptions, timeout time.Duration) (*appstoreWSConn, error) {
	if timeout <= 0 {
		timeout = appstoreSubscribeTimeout
	}
	u, err := url.Parse(appstoreSubscribeURLVar)
	if err != nil {
		return nil, err
	}
	conn, err := dialAppstoreSubscribe(ctx, u, opts, timeout)
	if err != nil {
		return nil, err
	}
	w, err := wsClientHandshake(conn, u, timeout)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return w, nil
}

func dialAppstoreSubscribe(ctx context.Context, u *url.URL, opts appstoreDialOptions, timeout time.Duration) (net.Conn, error) {
	hostname := u.Hostname()
	if hostname == "" {
		return nil, fmt.Errorf("subscribe URL 缺少主机名: %q", u.String())
	}
	port := 443
	if rawPort := u.Port(); rawPort != "" {
		parsedPort, err := strconv.Atoi(rawPort)
		if err != nil || parsedPort <= 0 || parsedPort > 65535 {
			return nil, fmt.Errorf("subscribe URL 端口无效: %q", rawPort)
		}
		port = parsedPort
	}

	proxyValue := strings.TrimSpace(opts.ProxyValue)
	fallbackDirect := opts.FallbackDirect
	if proxyValue == "" {
		envProxy, err := resolveEnvSubscribeProxy(u)
		if err != nil {
			return nil, err
		}
		proxyValue = envProxy
		fallbackDirect = false
	}

	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	raw, err := protocol.DialTCP(dialCtx, hostname, port, timeout, proxyValue, fallbackDirect)
	if err != nil {
		return nil, fmt.Errorf("连接 %s 失败: %w", net.JoinHostPort(hostname, strconv.Itoa(port)), err)
	}
	deadline, ok := dialCtx.Deadline()
	if !ok {
		deadline = time.Now().Add(timeout)
	}
	_ = raw.SetDeadline(deadline)

	var cfg *tls.Config
	if appstoreSubscribeTLSConfig != nil {
		cfg = appstoreSubscribeTLSConfig.Clone()
		if cfg.ServerName == "" {
			cfg.ServerName = hostname
		}
	} else {
		cfg = &tls.Config{ServerName: hostname, MinVersion: tls.VersionTLS12}
	}
	conn := tls.Client(raw, cfg)
	if err := conn.HandshakeContext(dialCtx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("TLS 握手失败: %w", err)
	}
	return conn, nil
}

func wsClientHandshake(conn net.Conn, u *url.URL, timeout time.Duration) (*appstoreWSConn, error) {
	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)

	req := "GET " + u.RequestURI() + " HTTP/1.1\r\n" +
		"Host: " + u.Host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"User-Agent: " + appstoreUserAgent + "\r\n\r\n"
	_ = conn.SetWriteDeadline(time.Now().Add(timeout))
	if _, err := conn.Write([]byte(req)); err != nil {
		return nil, fmt.Errorf("发送握手失败: %w", err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	br := bufio.NewReader(conn)
	var respHead []byte
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("读取握手响应失败: %w", err)
		}
		respHead = append(respHead, line...)
		if len(respHead) > 8192 {
			return nil, fmt.Errorf("握手响应异常膨胀")
		}
		if bytes.Equal(line, []byte("\r\n")) || bytes.Equal(line, []byte("\n")) {
			break
		}
	}
	head := string(respHead)
	if !strings.Contains(head, " 101 ") && !strings.Contains(head, "101\r\n") {
		first := strings.SplitN(head, "\r\n", 2)[0]
		return nil, fmt.Errorf("subscribe 握手被拒: %s", strings.TrimSpace(first))
	}
	want := base64.StdEncoding.EncodeToString(sha1Sum([]byte(key + websocketGUID)))
	if !strings.Contains(strings.ToLower(head), strings.ToLower(want)) {
		return nil, fmt.Errorf("subscribe 握手 Accept 校验失败")
	}
	return &appstoreWSConn{conn: conn, br: br}, nil
}

func sha1Sum(data []byte) []byte {
	s := sha1.Sum(data)
	return s[:]
}

func (w *appstoreWSConn) writeFrame(opcode byte, payload []byte, timeout time.Duration) error {
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	frame := make([]byte, 0, 14+len(payload))
	frame = append(frame, 0x80|opcode)
	n := len(payload)
	switch {
	case n <= 125:
		frame = append(frame, 0x80|byte(n))
	case n <= 0xffff:
		frame = append(frame, 0x80|126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 0x80|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		frame = append(frame, ext[:]...)
	}
	frame = append(frame, mask[:]...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	if timeout > 0 {
		_ = w.conn.SetWriteDeadline(time.Now().Add(timeout))
	}
	if _, err := w.conn.Write(frame); err != nil {
		return err
	}
	if timeout > 0 {
		_ = w.conn.SetWriteDeadline(time.Time{})
	}
	return nil
}

func (w *appstoreWSConn) readFrame() (byte, []byte, error) {
	var assembled []byte
	msgOpcode := byte(0)
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(w.br, hdr[:]); err != nil {
			return 0, nil, err
		}
		fin := hdr[0]&0x80 != 0
		opcode := hdr[0] & 0x0f
		masked := hdr[1]&0x80 != 0
		length := uint64(hdr[1] & 0x7f)
		switch length {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(w.br, ext[:]); err != nil {
				return 0, nil, err
			}
			length = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(w.br, ext[:]); err != nil {
				return 0, nil, err
			}
			length = binary.BigEndian.Uint64(ext[:])
		}
		if length > 1<<20 {
			return 0, nil, fmt.Errorf("websocket 帧过大: %d", length)
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(w.br, mask[:]); err != nil {
				return 0, nil, err
			}
		}
		payload := make([]byte, int(length))
		if _, err := io.ReadFull(w.br, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		if opcode >= 0x8 {
			return opcode, payload, nil
		}
		if opcode != wsOpContinuation {
			msgOpcode = opcode
		}
		assembled = append(assembled, payload...)
		if fin {
			if msgOpcode == 0 {
				msgOpcode = opcode
			}
			return msgOpcode, assembled, nil
		}
	}
}

func resolveEnvSubscribeProxy(target *url.URL) (string, error) {
	if target != nil {
		for _, k := range []string{"NO_PROXY", "no_proxy"} {
			if noProxy := strings.TrimSpace(os.Getenv(k)); noProxy != "" && hostMatchesNoProxy(target.Hostname(), noProxy) {
				return "", nil
			}
		}
	}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return normalizeEnvSubscribeProxy(v)
		}
	}
	return "", nil
}

func normalizeEnvSubscribeProxy(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "http-connect://" + trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("代理地址无效: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	var defaultPort string
	switch scheme {
	case "http", "http-connect":
		scheme = "http-connect"
		defaultPort = "80"
	case "socks5", "socks5h":
		scheme = "socks5"
		defaultPort = "1080"
	default:
		return "", fmt.Errorf("不支持的代理协议 %q（仅支持 http / http-connect / socks5 / socks5h）", u.Scheme)
	}
	hostname := u.Hostname()
	if hostname == "" {
		return "", fmt.Errorf("代理地址缺少主机名: %q", raw)
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	normalized := &url.URL{
		Scheme: scheme,
		User:   u.User,
		Host:   net.JoinHostPort(hostname, port),
	}
	return normalized.String(), nil
}

func hostMatchesNoProxy(host, noProxy string) bool {
	host = strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	if host == "" {
		return false
	}
	for _, entry := range strings.Split(noProxy, ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if entry == "*" {
			return true
		}
		if strings.HasPrefix(entry, "[") {
			if end := strings.Index(entry, "]"); end > 0 {
				entry = entry[1:end]
			}
		} else if colon := strings.LastIndex(entry, ":"); colon >= 0 && !strings.Contains(entry[:colon], ":") {
			entry = entry[:colon]
		}
		if entry == "" {
			continue
		}
		if strings.HasPrefix(entry, ".") {
			trimmed := strings.TrimPrefix(entry, ".")
			if host == trimmed || strings.HasSuffix(host, entry) {
				return true
			}
			continue
		}
		if host == entry || strings.HasSuffix(host, "."+entry) {
			return true
		}
	}
	return false
}
