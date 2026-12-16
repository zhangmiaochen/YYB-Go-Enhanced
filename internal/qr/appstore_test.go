package qr

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"yyb_go/internal/protocol"
)

var hex36RE = regexp.MustCompile(`^[0-9a-f]{36}$`)
var hex32RE = regexp.MustCompile(`^[0-9a-f]{32}$`)

func assertCallbackIdentityHeaders(t *testing.T, r *http.Request, wantState string) string {
	t.Helper()
	if ua := r.Header.Get("User-Agent"); !strings.Contains(ua, "YYBAppClient/") {
		t.Fatalf("callback User-Agent = %q, want YYBAppClient/<version>", ua)
	}
	if ref := r.Header.Get("Referer"); ref != appstoreReferer {
		t.Fatalf("callback Referer = %q, want %q", ref, appstoreReferer)
	}
	if gotState := r.URL.Query().Get("state"); gotState != wantState {
		t.Fatalf("callback query state = %q, want %q", gotState, wantState)
	}
	guidCk, err := r.Cookie("guid")
	if err != nil || guidCk.Value != wantState {
		t.Fatalf("callback guid cookie = %v (err=%v), want %q", guidCk, err, wantState)
	}
	qimeiCk, err := r.Cookie("qimei36")
	if err != nil || !hex36RE.MatchString(qimeiCk.Value) {
		t.Fatalf("callback qimei36 cookie = %v (err=%v), want 36-char lowercase hex", qimeiCk, err)
	}
	return qimeiCk.Value
}

func appstoreFixture(t *testing.T, rt roundTripFunc) (*Client, *Session) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Jar: jar, Transport: rt}
	return &Client{loginBuffers: protocol.NewLoginBufferClientWithHTTPClient(hc, time.Second)},
		&Session{Product: "appstore", AuthorizeCode: "private-test-code", State: "test-session", HTTPClient: hc, Jar: jar}
}

func TestAppstoreOAuthSessionState(t *testing.T) {
	registered := stubAppstoreRegister(t)
	previous := ""
	for _, product := range []string{"", "appstore"} {
		raw, err := OAuthURL(product)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		state := u.Query().Get("state")
		if len(state) != 32 || state == previous || u.Query().Get("redirect_uri") != OAuthRedirectURI || !strings.Contains(raw, url.QueryEscape(OAuthRedirectURI)) {
			t.Fatal("invalid state or nested redirect encoding")
		}
		previous = state
	}
	// OAuthURL 只生成 state/guid，不再发一次性登记 ping；订阅连接由会话持有。
	if got := registered(); len(got) != 0 {
		t.Fatalf("OAuthURL should not open subscriptions, got %d", len(got))
	}
}

func TestAppstoreCallbackFailureIsFinal(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{{0, "网络"}, {403, "HTTP 403"}, {200, "Cookie"}} {
		t.Run(tc.want, func(t *testing.T) {
			calls := 0
			c, s := appstoreFixture(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if tc.status == 0 {
					return nil, context.DeadlineExceeded
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader("private-body"))}, nil
			})
			for i := 0; i < 2; i++ {
				_, err := c.GetLoginBuffer(context.Background(), s)
				if err == nil || strings.Contains(err.Error(), "private-") || !strings.Contains(err.Error(), tc.want) {
					t.Error("incorrect or unsafe callback error")
				}
			}
			if calls != 1 || s.Credentials != nil || s.LoginBuffer != "" {
				t.Fatalf("callback attempts=%d or partial login", calls)
			}
			if poll, err := c.PollQRCode(context.Background(), s); !errors.As(err, new(*AppstoreCallbackError)) || poll.Code != "" || calls != 1 {
				t.Fatal("failed callback still reported as authorized")
			}
		})
	}
}

func TestQuickAppstoreTicketTimeoutAfterExchange(t *testing.T) {
	stubAppstoreRegister(t)
	callbacks, tickets := 0, 0
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			callbacks++
			return &http.Response{StatusCode: 200, Header: http.Header{"Set-Cookie": {"openid=test-id; Path=/", "accesstoken=test-token; Path=/"}}, Body: http.NoBody}, nil
		}
		tickets++
		if tickets == 1 {
			return nil, context.DeadlineExceeded
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0,"ext_info":{"list_s":{"login_buffer":{"value":["test-ticket"]}}}}`))}, nil
	})
	c, _ := appstoreFixture(t, rt)
	c.transport = rt
	result, err := c.GetLoginBufferFromCode(context.Background(), "test-code", "test-state")
	if err != nil || result.LoginBuffer != "test-ticket" || callbacks != 1 || tickets != 2 {
		t.Fatalf("quick login: callbacks=%d tickets=%d err=%v", callbacks, tickets, err)
	}
}

func TestAppstoreRedirectedForbiddenIsNotReplayed(t *testing.T) {
	calls := 0
	c, s := appstoreFixture(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return &http.Response{Request: r, StatusCode: 302, Header: http.Header{"Location": {"/finish?private-redirect"}}, Body: http.NoBody}, nil
		}
		return &http.Response{Request: r, StatusCode: 403, Body: http.NoBody}, nil
	})
	for i := 0; i < 2; i++ {
		_, err := c.GetLoginBuffer(context.Background(), s)
		var callback *AppstoreCallbackError
		if !errors.As(err, &callback) || !callback.Redirected || callback.Status != 403 || strings.Contains(err.Error(), "private-") {
			t.Fatal("expected sanitized rejection after redirect")
		}
	}
	if calls != 2 || s.Credentials != nil {
		t.Fatal("unexpected replay or partial save")
	}
}

func TestAppstoreBufferRetryDoesNotRepeatCallback(t *testing.T) {
	callbacks, tickets := 0, 0
	c, s := appstoreFixture(t, func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			if r.URL.Query().Get("state") != "test-session" {
				t.Fatal("callback lost session state")
			}
			callbacks++
			return &http.Response{StatusCode: 200, Header: http.Header{"Set-Cookie": {"openid=test-id; Path=/", "accesstoken=test-token; Path=/"}}, Body: http.NoBody}, nil
		}
		tickets++
		if tickets == 1 {
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0,"ext_info":{"list_s":{"login_buffer":{"value":["test-ticket"]}}}}`))}, nil
	})
	if _, err := c.GetLoginBuffer(context.Background(), s); err == nil {
		t.Fatal("accepted failed ticket")
	}
	for i := 0; i < 2; i++ {
		result, err := c.GetLoginBuffer(context.Background(), s)
		if err != nil || result.LoginBuffer != "test-ticket" {
			t.Fatal("ticket recovery failed", err)
		}
	}
	if callbacks != 1 || tickets != 2 {
		t.Fatalf("callbacks=%d tickets=%d", callbacks, tickets)
	}
}

func TestAppstoreCallbackSendsClientIdentityHeadersAndCookies(t *testing.T) {
	seenGUIDs := map[string]bool{}
	seenQimeis := map[string]bool{}

	for i := 0; i < 2; i++ {
		state, err := randomHex(16)
		if err != nil {
			t.Fatal(err)
		}
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		var rt roundTripFunc
		rt = func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/pc_yyb/pcyyb_oauth":
				qimei := assertCallbackIdentityHeaders(t, r, state)
				if seenGUIDs[state] || seenQimeis[qimei] {
					t.Fatalf("expected distinct dynamic identity per session: guid=%s qimei=%s", state, qimei)
				}
				seenGUIDs[state] = true
				seenQimeis[qimei] = true
				return &http.Response{
					Request:    r,
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location": {"https://static.pc.yyb.qq.com/login/login_result.html"},
						"Set-Cookie": {
							"openid=test-openid; Domain=.qq.com; Path=/",
							"accesstoken=test-access; Domain=.qq.com; Path=/",
							"refreshtoken=test-refresh; Domain=.qq.com; Path=/",
							"expires_in=7200; Domain=.qq.com; Path=/",
							"logintype=WX; Domain=.qq.com; Path=/",
						},
					},
					Body: http.NoBody,
				}, nil
			case "/login/login_result.html":
				if ck, _ := r.Cookie("guid"); ck != nil {
					t.Fatalf("unexpected guid cookie leaked on redirect: %v", ck)
				}
				return &http.Response{Request: r, StatusCode: http.StatusOK, Body: http.NoBody}, nil
			case "/pc_yyb_auth/pcyyb_get_wx_login_buffer_auth":
				return &http.Response{
					Request:    r,
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"code":0,"ext_info":{"list_s":{"login_buffer":{"value":["test-ticket"]}}}}`)),
				}, nil
			default:
				t.Fatalf("unexpected request URL: %s", r.URL.String())
				return nil, nil
			}
		}
		hc := &http.Client{Jar: jar, Transport: rt}
		c := &Client{loginBuffers: protocol.NewLoginBufferClientWithHTTPClient(hc, time.Second)}
		s := &Session{Product: "appstore", AuthorizeCode: "test-code", ClientGUID: state, State: state, HTTPClient: hc, Jar: jar}
		res, err := c.GetLoginBuffer(context.Background(), s)
		if err != nil {
			t.Fatalf("GetLoginBuffer() error = %v", err)
		}
		if res.LoginBuffer != "test-ticket" || res.Credentials.OpenID != "test-openid" || res.Credentials.AccessToken != "test-access" || res.Credentials.RefreshToken != "test-refresh" {
			t.Fatalf("unexpected result: %#v", res)
		}
	}
}

func TestCreateAppstoreSessionBindsGUIDAndQimei36(t *testing.T) {
	stubAppstoreRegister(t)
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if ua := r.Header.Get("User-Agent"); !strings.Contains(ua, "YYBAppClient/") {
			t.Fatalf("qrconnect User-Agent = %q, want YYBAppClient/<version>", ua)
		}
		return &http.Response{
			Request:    r,
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`<img src="/connect/qrcode/testuuid123">`)),
		}, nil
	})
	c := &Client{timeout: time.Second, transport: rt}
	sess, err := c.CreateSessionForProduct(context.Background(), "appstore")
	if err != nil {
		t.Fatalf("CreateSessionForProduct() error = %v", err)
	}
	if sess.WXUUID != "testuuid123" {
		t.Fatalf("WXUUID = %q, want testuuid123", sess.WXUUID)
	}
	if !hex32RE.MatchString(sess.State) || sess.ClientGUID != sess.State {
		t.Fatalf("State=%q ClientGUID=%q, want matching 32-char lowercase hex", sess.State, sess.ClientGUID)
	}
	if !hex36RE.MatchString(sess.Qimei36) {
		t.Fatalf("Qimei36=%q, want 36-char lowercase hex", sess.Qimei36)
	}
}

func TestQuickAppstoreLoginSendsRequiredCallbackHeaders(t *testing.T) {
	registered := stubAppstoreRegister(t)
	var gotState, gotGUIDCookie, gotQimei string
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			gotState = r.URL.Query().Get("state")
			if c, err := r.Cookie("guid"); err == nil {
				gotGUIDCookie = c.Value
			}
			gotQimei = assertCallbackIdentityHeaders(t, r, gotState)
			return &http.Response{
				Request:    r,
				StatusCode: http.StatusOK,
				Header:     http.Header{"Set-Cookie": {"openid=test-id; Path=/", "accesstoken=test-token; Path=/"}},
				Body:       http.NoBody,
			}, nil
		}
		return &http.Response{
			Request:    r,
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"code":0,"ext_info":{"list_s":{"login_buffer":{"value":["quick-ticket"]}}}}`)),
		}, nil
	})
	c := &Client{
		timeout:      time.Second,
		transport:    rt,
		loginBuffers: protocol.NewLoginBufferClientWithHTTPClient(&http.Client{Transport: rt}, time.Second),
	}
	res, err := c.GetLoginBufferFromCode(context.Background(), "quick-code", "browser-supplied-state")
	if err != nil {
		t.Fatalf("GetLoginBufferFromCode() error = %v", err)
	}
	if res.LoginBuffer != "quick-ticket" || !hex32RE.MatchString(gotState) || gotState == "browser-supplied-state" || gotGUIDCookie != gotState || !hex36RE.MatchString(gotQimei) {
		t.Fatalf("unexpected result: state=%q cookie=%q qimei=%q", gotState, gotGUIDCookie, gotQimei)
	}
	if res.Credentials.DeviceGUID != gotState {
		t.Fatalf("DeviceGUID = %q, want %q", res.Credentials.DeviceGUID, gotState)
	}

	const bound = "3fe3a92a0f5c32debd8dc2f8df1c2192"
	resBound, err := c.GetLoginBufferFromCodeForProductDevice(context.Background(), "quick-code-2", "appstore", bound, bound, "")
	if err != nil {
		t.Fatalf("GetLoginBufferFromCodeForProductDevice() error = %v", err)
	}
	if gotState != bound || gotGUIDCookie != bound || resBound.Credentials.DeviceGUID != bound {
		t.Fatalf("bound device not reused: state=%q cookie=%q creds=%q", gotState, gotGUIDCookie, resBound.Credentials.DeviceGUID)
	}
	// 每次换票都会确保该 guid 的订阅连接在线：未绑定新建设备 + 绑定设备复用各一次。
	if got := registered(); len(got) != 2 || got[1] != bound {
		t.Fatalf("expected subscription for new guid and bound guid %s, got %v", bound, got)
	}
}

// 应用宝回调只有在 guid 对应的 wss subscribe 连接在线时才会放行。
// 这里模拟回调网关：连接不在线返回 403，在线返回登录 Cookie，验证扫码会话
// 从生成二维码到回调换票全程保持订阅在线。
func TestAppstoreSessionKeepsSubscriptionOnlineThroughCallback(t *testing.T) {
	srv := startMockSubscribeServer(t)
	useMockSubscribeServer(t, srv)
	clearProxyEnv(t)

	var (
		callbackGUID, callbackQimei string
		wsActiveAtCallback          bool
	)
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Host, "open.weixin.qq.com") && r.URL.Path == "/connect/qrconnect":
			return &http.Response{
				Request: r, StatusCode: http.StatusOK,
				Header: http.Header{"Content-Type": {"text/html"}},
				Body:   io.NopCloser(strings.NewReader(`<img src="/connect/qrcode/testuuid123">`)),
			}, nil
		case strings.HasSuffix(r.URL.Host, "open.weixin.qq.com") && strings.HasPrefix(r.URL.Path, "/connect/qrcode/"):
			var buf bytes.Buffer
			if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
				t.Fatal(err)
			}
			return &http.Response{
				Request: r, StatusCode: http.StatusOK,
				Header: http.Header{"Content-Type": {"image/png"}},
				Body:   io.NopCloser(&buf),
			}, nil
		case r.URL.Host == "yybadaccess.3g.qq.com" && r.URL.Path == "/pc_yyb/pcyyb_oauth":
			callbackGUID = r.URL.Query().Get("state")
			if ck, err := r.Cookie("qimei36"); err == nil {
				callbackQimei = ck.Value
			}
			wsActiveAtCallback = srv.isActive(callbackGUID)
			if !wsActiveAtCallback {
				return &http.Response{Request: r, StatusCode: http.StatusForbidden, Body: http.NoBody}, nil
			}
			return &http.Response{
				Request: r, StatusCode: http.StatusOK,
				Header: http.Header{"Set-Cookie": {"openid=sub-openid; Path=/", "accesstoken=sub-token; Path=/"}},
				Body:   http.NoBody,
			}, nil
		case strings.Contains(r.URL.Path, "login_buffer"):
			return &http.Response{
				Request: r, StatusCode: http.StatusOK,
				Body: io.NopCloser(strings.NewReader(`{"code":0,"ext_info":{"list_s":{"login_buffer":{"value":["sub-ticket"]}}}}`)),
			}, nil
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
			return nil, nil
		}
	})
	c := &Client{
		timeout:      time.Second,
		transport:    rt,
		loginBuffers: protocol.NewLoginBufferClientWithHTTPClient(&http.Client{Transport: rt}, time.Second),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	img, err := c.GetQRCodeImageForProduct(ctx, "appstore")
	if err != nil {
		t.Fatalf("GetQRCodeImageForProduct() error = %v", err)
	}
	sess := img.Session
	if !srv.isActive(sess.State) {
		t.Fatal("subscription must be online as soon as the QR session exists")
	}
	frames := srv.framesSnapshot()
	if len(frames) != 1 || frames[0].GUID != sess.State || frames[0].Type != 1 || frames[0].Qimei36 != sess.Qimei36 {
		t.Fatalf("subscribe frame = %+v, want guid=%s type=1 qimei36=%s", frames, sess.State, sess.Qimei36)
	}

	// 模拟用户扫码授权后回调换票。
	sess.AuthorizeCode = "scan-code"
	result, err := c.GetLoginBuffer(ctx, sess)
	if err != nil {
		t.Fatalf("GetLoginBuffer() error = %v", err)
	}
	if !wsActiveAtCallback {
		t.Fatal("pcyyb_oauth callback was sent while subscription was offline")
	}
	if callbackGUID != sess.State || callbackQimei != sess.Qimei36 {
		t.Fatalf("callback state/qimei = %s/%s, want %s/%s", callbackGUID, callbackQimei, sess.State, sess.Qimei36)
	}
	if result.LoginBuffer != "sub-ticket" || result.Credentials.DeviceGUID != sess.State || result.Credentials.DeviceQimei36 != sess.Qimei36 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if !srv.isActive(sess.State) {
		t.Fatal("subscription should stay online until the session is closed")
	}

	// 会话释放后订阅连接关闭。
	sess.Close()
	waitFor(t, 3*time.Second, func() bool { return srv.activeConnections() == 0 }, "subscription should close after session.Close")
}
