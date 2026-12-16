package qr

import (
	"bufio"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func stubAppstoreRegister(t *testing.T) func() []string {
	t.Helper()
	orig := acquireAppstoreSubscriptionFn
	var mu sync.Mutex
	var recorded []string
	acquireAppstoreSubscriptionFn = func(_ context.Context, guid, qimei string, _ appstoreDialOptions) (*appstoreSubscription, error) {
		mu.Lock()
		recorded = append(recorded, guid)
		mu.Unlock()
		return &appstoreSubscription{guid: guid, qimei36: qimei, online: true, ctx: context.Background()}, nil
	}
	t.Cleanup(func() { acquireAppstoreSubscriptionFn = orig })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), recorded...)
	}
}

func TestAppstoreDeviceNormalizationAndResolve(t *testing.T) {
	const (
		validGUID  = "3fe3a92a0f5c32debd8dc2f8df1c2192"
		validQimei = "40c13e04ccc4ffd286e095a9300015718618"
	)

	gotGUID, err := normalizeAppstoreGUID(" 3FE3A92A-0F5C-32DE-BD8D-C2F8DF1C2192 ")
	if err != nil || gotGUID != validGUID {
		t.Fatalf("normalizeAppstoreGUID() = %q, err=%v", gotGUID, err)
	}
	for _, bad := range []string{"", "zzzz", "0123", strings.Repeat("g", 32)} {
		if _, err := normalizeAppstoreGUID(bad); err == nil {
			t.Fatalf("expected error for malformed guid %q", bad)
		}
	}
	if q := normalizeAppstoreQimei36(strings.ToUpper(validQimei)); q != validQimei {
		t.Fatalf("normalizeAppstoreQimei36() = %q", q)
	}
	if q := normalizeAppstoreQimei36("short"); q != "" {
		t.Fatalf("expected empty for invalid qimei, got %q", q)
	}

	// 1. 未绑定设备生成独立 UUIDv4 与 36 位 qimei36
	dev1, err := resolveAppstoreDevice(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	dev2, err := resolveAppstoreDevice(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !hex32RE.MatchString(dev1.GUID) || !hex32RE.MatchString(dev2.GUID) || dev1.GUID == dev2.GUID {
		t.Fatalf("expected distinct 32-hex guids, got %+v and %+v", dev1, dev2)
	}
	if !hex36RE.MatchString(dev1.Qimei36) || dev1.Qimei36 == dev2.Qimei36 {
		t.Fatalf("expected distinct 36-hex qimei36, got %+v and %+v", dev1, dev2)
	}

	// 2. 已绑定设备复用原 guid 与原 qimei36
	reused, err := resolveAppstoreDevice(context.Background(), validGUID, validQimei)
	if err != nil {
		t.Fatal(err)
	}
	if reused.GUID != validGUID || reused.Qimei36 != validQimei {
		t.Fatalf("reused = %+v", reused)
	}

	// 3. 已绑定设备但缺少 qimei36 时补生成一个合法值
	reusedNoQimei, err := resolveAppstoreDevice(context.Background(), validGUID, "")
	if err != nil {
		t.Fatal(err)
	}
	if reusedNoQimei.GUID != validGUID || !hex36RE.MatchString(reusedNoQimei.Qimei36) {
		t.Fatalf("reusedNoQimei = %+v", reusedNoQimei)
	}

	// 4. 非法绑定 guid 直接报错
	if _, err := resolveAppstoreDevice(context.Background(), "not-hex", ""); err == nil {
		t.Fatal("expected error for malformed bound guid")
	}
}

type recordedRegisterFrame struct {
	GUID    string  `json:"guid"`
	Type    float64 `json:"type"`
	Qimei36 string  `json:"qimei36"`
}

type mockSubscribeServer struct {
	addr      string
	tlsConfig *tls.Config
	ln        net.Listener

	mu          sync.Mutex
	frames      []recordedRegisterFrame
	active      map[string]int
	activeTotal int
	accepted    int
	conns       map[net.Conn]struct{}
}

func startMockSubscribeServer(t *testing.T) *mockSubscribeServer {
	t.Helper()
	seed := httptest.NewTLSServer(http.NotFoundHandler())
	cert := seed.Certificate()
	certs := seed.TLS.Certificates
	seed.Close()

	pool := x509.NewCertPool()
	pool.AddCert(cert)
	clientTLS := &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: certs,
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls.Listen() error = %v", err)
	}
	srv := &mockSubscribeServer{
		addr:      ln.Addr().String(),
		tlsConfig: clientTLS,
		ln:        ln,
		active:    map[string]int{},
		conns:     map[net.Conn]struct{}{},
	}
	t.Cleanup(func() {
		_ = ln.Close()
		srv.dropAll()
	})
	go srv.serve()
	return srv
}

func (s *mockSubscribeServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.accepted++
		s.conns[conn] = struct{}{}
		s.mu.Unlock()
		go s.handle(conn)
	}
}

func (s *mockSubscribeServer) handle(conn net.Conn) {
	defer func() {
		_ = conn.Close()
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
	}()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	if req.URL.Path != "/pcyyb/subscribe" {
		_, _ = io.WriteString(conn, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n")
		return
	}
	key := req.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		_, _ = io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n")
		return
	}
	sum := sha1.Sum([]byte(key + websocketGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := io.WriteString(conn, resp); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})

	registeredGUID := ""
	defer func() {
		if registeredGUID != "" {
			s.mu.Lock()
			if s.active[registeredGUID] > 0 {
				s.active[registeredGUID]--
			}
			s.activeTotal--
			s.mu.Unlock()
		}
	}()

	for {
		op, payload, err := readClientWSFrame(br)
		if err != nil {
			return
		}
		switch op {
		case wsOpText:
			var msg recordedRegisterFrame
			if json.Unmarshal(payload, &msg) != nil {
				return
			}
			s.mu.Lock()
			s.frames = append(s.frames, msg)
			if registeredGUID == "" {
				registeredGUID = msg.GUID
				s.active[msg.GUID]++
				s.activeTotal++
			}
			s.mu.Unlock()
			if err := writeServerWSFrame(conn, wsOpText, []byte(`{"Ret":0,"Msg":"ok"}`)); err != nil {
				return
			}
		case wsOpPing:
			if err := writeServerWSFrame(conn, wsOpPong, payload); err != nil {
				return
			}
		case wsOpPong:
		case wsOpClose:
			return
		}
	}
}

func (s *mockSubscribeServer) framesSnapshot() []recordedRegisterFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedRegisterFrame(nil), s.frames...)
}

func (s *mockSubscribeServer) isActive(guid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[guid] > 0
}

func (s *mockSubscribeServer) activeConnections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeTotal
}

func (s *mockSubscribeServer) acceptedConnections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accepted
}

func (s *mockSubscribeServer) dropAll() {
	s.mu.Lock()
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func readClientWSFrame(r io.Reader) (byte, []byte, error) {
	var header [2]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	opcode := header[0] & 0x0f
	masked := header[1]&0x80 != 0
	length := int64(header[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint64(ext[:]))
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return opcode, payload, nil
}

func writeServerWSFrame(w io.Writer, opcode byte, payload []byte) error {
	frame := []byte{0x80 | opcode}
	n := len(payload)
	switch {
	case n <= 125:
		frame = append(frame, byte(n))
	case n <= 0xffff:
		frame = append(frame, 126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		frame = append(frame, ext[:]...)
	}
	frame = append(frame, payload...)
	_, err := w.Write(frame)
	return err
}

func useMockSubscribeServer(t *testing.T, srv *mockSubscribeServer) {
	t.Helper()
	origURL := appstoreSubscribeURLVar
	origTLS := appstoreSubscribeTLSConfig
	appstoreSubscribeURLVar = "wss://" + srv.addr + "/pcyyb/subscribe"
	appstoreSubscribeTLSConfig = srv.tlsConfig
	t.Cleanup(func() {
		appstoreSubscribeURLVar = origURL
		appstoreSubscribeTLSConfig = origTLS
	})
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s (timeout %s)", msg, timeout)
}

func TestAppstoreSubscriptionStaysOnlineUntilReleased(t *testing.T) {
	srv := startMockSubscribeServer(t)
	useMockSubscribeServer(t, srv)
	clearProxyEnv(t)
	const guid = "3fe3a92a0f5c32debd8dc2f8df1c2192"
	const qimei = "40c13e04ccc4ffd286e095a9300015718618"

	sub, err := acquireAppstoreSubscription(context.Background(), guid, qimei, appstoreDialOptions{Timeout: 3 * time.Second})
	if err != nil {
		t.Fatalf("acquireAppstoreSubscription() error = %v", err)
	}
	if !sub.Online() {
		t.Fatal("subscription should be online after ack")
	}
	frames := srv.framesSnapshot()
	if len(frames) != 1 || frames[0].GUID != guid || frames[0].Type != 1 || frames[0].Qimei36 != qimei {
		t.Fatalf("subscribe frames = %+v, want guid/type=1/qimei36", frames)
	}
	if !srv.isActive(guid) || srv.activeConnections() != 1 {
		t.Fatalf("server should hold exactly one active connection for guid, active=%d", srv.activeConnections())
	}

	// 长连接在持有期间必须一直在线（回调依赖它放行）。
	time.Sleep(300 * time.Millisecond)
	if !sub.Online() || !srv.isActive(guid) {
		t.Fatal("subscription dropped while still held")
	}

	// 同一 guid 再次获取应复用同一条连接。
	sub2, err := acquireAppstoreSubscription(context.Background(), guid, qimei, appstoreDialOptions{Timeout: 3 * time.Second})
	if err != nil || sub2 != sub {
		t.Fatalf("expected reused subscription, err=%v", err)
	}
	if srv.acceptedConnections() != 1 {
		t.Fatalf("accepted connections = %d, want 1", srv.acceptedConnections())
	}

	// 释放引用归零后，宽限期结束连接关闭。
	sub.Release()
	sub2.Release()
	waitFor(t, 3*time.Second, func() bool { return srv.activeConnections() == 0 && !sub.Online() }, "subscription connection should close after release")
}

func TestAppstoreSubscriptionReconnectsAfterDrop(t *testing.T) {
	srv := startMockSubscribeServer(t)
	useMockSubscribeServer(t, srv)
	clearProxyEnv(t)
	const guid = "4fe3a92a0f5c32debd8dc2f8df1c2192"
	const qimei = "50c13e04ccc4ffd286e095a9300015718618"

	sub, err := acquireAppstoreSubscription(context.Background(), guid, qimei, appstoreDialOptions{Timeout: 3 * time.Second})
	if err != nil {
		t.Fatalf("acquireAppstoreSubscription() error = %v", err)
	}
	defer sub.Release()

	// 服务端强制断开，客户端应自动重连并重新发送订阅帧。
	srv.dropAll()
	waitFor(t, 3*time.Second, func() bool {
		return sub.Online() && srv.isActive(guid) && len(srv.framesSnapshot()) >= 2
	}, "subscription should reconnect after server drop")

	frames := srv.framesSnapshot()
	if len(frames) < 2 || frames[len(frames)-1].GUID != guid || frames[len(frames)-1].Type != 1 || frames[len(frames)-1].Qimei36 != qimei {
		t.Fatalf("reconnect frames = %+v", frames)
	}
}

func TestAppstoreSubscriptionRejectsBadRequest(t *testing.T) {
	srv := startMockSubscribeServer(t)
	useMockSubscribeServer(t, srv)
	clearProxyEnv(t)
	if _, err := acquireAppstoreSubscription(context.Background(), "bad-guid", "short", appstoreDialOptions{Timeout: time.Second}); err == nil {
		t.Fatal("expected malformed guid to be rejected")
	}
}

func startMockHTTPConnectProxy(t *testing.T, wantUser, wantPass string) (addr string, calls func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var mu sync.Mutex
	count := 0
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))

	go func() {
		for {
			clientConn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					_, _ = io.WriteString(c, "HTTP/1.1 400 Bad Request\r\n\r\n")
					return
				}
				if wantUser != "" && req.Header.Get("Proxy-Authorization") != wantAuth {
					_, _ = io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n")
					return
				}
				upstream, err := net.DialTimeout("tcp", req.Host, 2*time.Second)
				if err != nil {
					_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				defer upstream.Close()
				mu.Lock()
				count++
				mu.Unlock()
				if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					return
				}
				_ = c.SetDeadline(time.Time{})
				pipeBoth(c, br, upstream)
			}(clientConn)
		}
	}()

	return ln.Addr().String(), func() int {
		mu.Lock()
		defer mu.Unlock()
		return count
	}
}

func startMockSOCKS5Proxy(t *testing.T, wantUser, wantPass string) (addr string, calls func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var mu sync.Mutex
	count := 0

	go func() {
		for {
			clientConn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))

				var greet [2]byte
				if _, err := io.ReadFull(c, greet[:]); err != nil || greet[0] != 0x05 {
					return
				}
				methods := make([]byte, greet[1])
				if _, err := io.ReadFull(c, methods); err != nil {
					return
				}
				hasUserPass := false
				for _, m := range methods {
					if m == 0x02 {
						hasUserPass = true
					}
				}
				if wantUser != "" {
					if !hasUserPass {
						_, _ = c.Write([]byte{0x05, 0xff})
						return
					}
					_, _ = c.Write([]byte{0x05, 0x02})
					var verLen [2]byte
					if _, err := io.ReadFull(c, verLen[:]); err != nil || verLen[0] != 0x01 {
						return
					}
					user := make([]byte, verLen[1])
					if _, err := io.ReadFull(c, user); err != nil {
						return
					}
					var plen [1]byte
					if _, err := io.ReadFull(c, plen[:]); err != nil {
						return
					}
					pass := make([]byte, plen[0])
					if _, err := io.ReadFull(c, pass); err != nil {
						return
					}
					if string(user) != wantUser || string(pass) != wantPass {
						_, _ = c.Write([]byte{0x01, 0x01})
						return
					}
					_, _ = c.Write([]byte{0x01, 0x00})
				} else {
					_, _ = c.Write([]byte{0x05, 0x00})
				}

				var reqHead [4]byte
				if _, err := io.ReadFull(c, reqHead[:]); err != nil || reqHead[0] != 0x05 || reqHead[1] != 0x01 {
					return
				}
				var host string
				switch reqHead[3] {
				case 0x01:
					var ip [4]byte
					if _, err := io.ReadFull(c, ip[:]); err != nil {
						return
					}
					host = net.IP(ip[:]).String()
				case 0x03:
					var l [1]byte
					if _, err := io.ReadFull(c, l[:]); err != nil {
						return
					}
					b := make([]byte, l[0])
					if _, err := io.ReadFull(c, b); err != nil {
						return
					}
					host = string(b)
				default:
					return
				}
				var portBuf [2]byte
				if _, err := io.ReadFull(c, portBuf[:]); err != nil {
					return
				}
				port := binary.BigEndian.Uint16(portBuf[:])

				upstream, err := net.DialTimeout("tcp", net.JoinHostPort(host, itoaPort(port)), 2*time.Second)
				if err != nil {
					_, _ = c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer upstream.Close()
				mu.Lock()
				count++
				mu.Unlock()
				if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
					return
				}
				_ = c.SetDeadline(time.Time{})
				pipeBoth(c, c, upstream)
			}(clientConn)
		}
	}()

	return ln.Addr().String(), func() int {
		mu.Lock()
		defer mu.Unlock()
		return count
	}
}

func itoaPort(p uint16) string {
	if p == 0 {
		return "0"
	}
	var buf [5]byte
	i := len(buf)
	for p > 0 {
		i--
		buf[i] = byte('0' + p%10)
		p /= 10
	}
	return string(buf[i:])
}

func pipeBoth(c net.Conn, clientReader io.Reader, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, clientReader)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(c, upstream)
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

func TestAppstoreSubscriptionViaDirectAndAuthenticatedProxies(t *testing.T) {
	srv := startMockSubscribeServer(t)
	useMockSubscribeServer(t, srv)
	clearProxyEnv(t)

	acquireOnce := func(guid string, opts appstoreDialOptions) {
		t.Helper()
		if opts.Timeout <= 0 {
			opts.Timeout = 3 * time.Second
		}
		sub, err := acquireAppstoreSubscription(context.Background(), guid, "", opts)
		if err != nil {
			t.Fatalf("acquire %s error = %v", guid, err)
		}
		defer sub.Release()
	}

	const (
		guidDirect = "11111111111111111111111111111111"
		guidHTTP   = "22222222222222222222222222222222"
		guidSOCKS  = "33333333333333333333333333333333"
		guidEnvH   = "44444444444444444444444444444444"
		guidNoPrx  = "55555555555555555555555555555555"
		guidEnvAll = "66666666666666666666666666666666"
	)

	// 1. 直连
	acquireOnce(guidDirect, appstoreDialOptions{})
	if !srv.isActive(guidDirect) {
		t.Fatal("direct subscription not active")
	}

	// 2. 账号显式带鉴权 HTTP CONNECT 代理
	httpProxyAddr, httpProxyCalls := startMockHTTPConnectProxy(t, "alice", "s3cr3t")
	acquireOnce(guidHTTP, appstoreDialOptions{ProxyValue: "http-connect://alice:s3cr3t@" + httpProxyAddr})
	if httpProxyCalls() != 1 || !srv.isActive(guidHTTP) {
		t.Fatalf("http-connect proxy calls=%d active=%v", httpProxyCalls(), srv.isActive(guidHTTP))
	}

	// 3. 账号显式带鉴权 SOCKS5 代理
	socksAddr, socksCalls := startMockSOCKS5Proxy(t, "bob", "pw123")
	acquireOnce(guidSOCKS, appstoreDialOptions{ProxyValue: "socks5://bob:pw123@" + socksAddr})
	if socksCalls() != 1 || !srv.isActive(guidSOCKS) {
		t.Fatalf("socks5 proxy calls=%d active=%v", socksCalls(), srv.isActive(guidSOCKS))
	}

	// 4. 进程环境变量 HTTPS_PROXY 与 ALL_PROXY=socks5h://
	t.Setenv("HTTPS_PROXY", "http://alice:s3cr3t@"+httpProxyAddr)
	acquireOnce(guidEnvH, appstoreDialOptions{})
	if httpProxyCalls() != 2 || !srv.isActive(guidEnvH) {
		t.Fatalf("expected env HTTPS_PROXY to use proxy (calls=%d)", httpProxyCalls())
	}

	// 5. NO_PROXY 命中时跳过环境变量代理直连
	t.Setenv("NO_PROXY", "127.0.0.1")
	acquireOnce(guidNoPrx, appstoreDialOptions{})
	if httpProxyCalls() != 2 || !srv.isActive(guidNoPrx) {
		t.Fatalf("expected NO_PROXY to skip proxy, got calls=%d", httpProxyCalls())
	}

	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("ALL_PROXY", "socks5h://bob:pw123@"+socksAddr)
	acquireOnce(guidEnvAll, appstoreDialOptions{})
	if socksCalls() != 2 || !srv.isActive(guidEnvAll) {
		t.Fatalf("expected env ALL_PROXY socks5h to use proxy, calls=%d", socksCalls())
	}

	frames := srv.framesSnapshot()
	if len(frames) != 6 {
		t.Fatalf("recorded frame count = %d, want 6", len(frames))
	}
	for i, f := range frames {
		if !hex32RE.MatchString(f.GUID) || f.Type != 1 || !hex36RE.MatchString(f.Qimei36) {
			t.Fatalf("frame[%d] = %+v, want valid guid, type=1, 36-hex qimei36", i, f)
		}
	}

	// 释放后所有连接最终关闭
	waitFor(t, 4*time.Second, func() bool { return srv.activeConnections() == 0 }, "all subscriptions should close after release")
}

func TestNormalizeEnvSubscribeProxyAndNoProxy(t *testing.T) {
	cases := []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{raw: "127.0.0.1:7890", want: "http-connect://127.0.0.1:7890"},
		{raw: "http://proxy.local", want: "http-connect://proxy.local:80"},
		{raw: "http://u:p@10.0.0.2:8080", want: "http-connect://u:p@10.0.0.2:8080"},
		{raw: "socks5h://bob:pw@127.0.0.1", want: "socks5://bob:pw@127.0.0.1:1080"},
		{raw: "https://proxy.local:8443", wantErr: true},
	}
	for _, tc := range cases {
		got, err := normalizeEnvSubscribeProxy(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Fatalf("normalizeEnvSubscribeProxy(%q) err=%v wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("normalizeEnvSubscribeProxy(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	if !hostMatchesNoProxy("yybadaccessuse.3g.qq.com", "foo.com, .3g.qq.com") {
		t.Fatal("expected suffix .3g.qq.com to match")
	}
	if !hostMatchesNoProxy("127.0.0.1", "localhost,127.0.0.1:8080") {
		t.Fatal("expected 127.0.0.1:8080 entry to match host 127.0.0.1")
	}
	if hostMatchesNoProxy("yybadaccessuse.3g.qq.com", "qq.cn,10.0.0.1") {
		t.Fatal("unexpected NO_PROXY match")
	}
}
