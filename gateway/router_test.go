package gateway

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"code-bench/models"
	commonAudit "code-common/backend/audit"

	"github.com/gin-gonic/gin"
)

func TestIsAllowedProxySubpath(t *testing.T) {
	allowed := []string{
		"/api",
		"/api/",
		"/api/tasks",
		"/api/tasks/123",
		"/v1",
		"/v1/chat/completions",
		"/assets/remoteEntry.js",
		"/assets/index-abc.js",
		"/remoteEntry.js",
	}
	for _, p := range allowed {
		if !IsAllowedProxySubpath(p) {
			t.Errorf("expected subpath %q to be allowed", p)
		}
	}

	denied := []string{
		"",
		"/",
		"/dashboard",
		"/settings/profile",
		"/apiv2/foo",
		"/v10/bar",
		"/assets",
		"/other/remoteEntry.js",
	}
	for _, p := range denied {
		if IsAllowedProxySubpath(p) {
			t.Errorf("expected subpath %q to be denied (SPA fallback)", p)
		}
	}
}

func TestRouter_WhitelistSPAFallbackHotReloadAndDisable(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied:" + r.URL.Path))
	}))
	defer upstream.Close()

	router := NewRouter(false)

	var lastHandled bool
	var lastAuditSkip bool
	engine := gin.New()
	engine.NoRoute(func(c *gin.Context) {
		lastHandled = router.HandleNoRoute(c)
		if val, ok := c.Get(commonAudit.ContextAuditSkip); ok {
			lastAuditSkip, _ = val.(bool)
		}
		if !lastHandled {
			c.String(http.StatusTeapot, "spa-fallback")
		}
	})

	portal := httptest.NewServer(engine)
	defer portal.Close()
	client := portal.Client()

	doGet := func(path string) (int, string) {
		t.Helper()
		resp, err := client.Get(portal.URL + path)
		if err != nil {
			t.Fatalf("GET %s failed: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// 1. 初始快照为空，应全部走 SPA fallback
	code, _ := doGet("/monitor/api/tasks")
	if code != http.StatusTeapot || lastHandled {
		t.Fatalf("expected SPA fallback before module loaded, got code=%d handled=%v", code, lastHandled)
	}

	// 2. 热更新加载新模块 monitor
	if err := router.ReloadFromModules([]models.PortalModule{
		{Key: "monitor", URL: upstream.URL, Stage: models.ModuleStagePublished},
	}); err != nil {
		t.Fatalf("ReloadFromModules failed: %v", err)
	}
	if router.ActiveCount() != 1 {
		t.Fatalf("expected 1 active module, got %d", router.ActiveCount())
	}

	// 3. 白名单路径被透明反代且设置 audit skip
	for _, p := range []string{"/monitor/api", "/monitor/api/tasks", "/monitor/v1/chat", "/monitor/assets/remoteEntry.js", "/monitor/remoteEntry.js"} {
		lastAuditSkip = false
		code, body := doGet(p)
		if code != http.StatusOK || body != "proxied:"+p {
			t.Errorf("path %q expected proxied response, got code=%d body=%q", p, code, body)
		}
		if !lastAuditSkip {
			t.Errorf("path %q expected commonAudit.Skip(c) to be set", p)
		}
	}

	// 4. SPA 子路由不被劫持（保护 F5 刷新）
	for _, p := range []string{"/monitor", "/monitor/", "/monitor/dashboard", "/monitor/settings/alerts"} {
		lastAuditSkip = false
		code, _ = doGet(p)
		if code != http.StatusTeapot || lastHandled {
			t.Errorf("SPA path %q should NOT be proxied, got code=%d handled=%v", p, code, lastHandled)
		}
	}

	// 5. 模块切换为 disabled 后立即停止代理
	if err := router.ReloadFromModules([]models.PortalModule{
		{Key: "monitor", URL: upstream.URL, Stage: models.ModuleStageDisabled},
	}); err != nil {
		t.Fatalf("ReloadFromModules disable failed: %v", err)
	}
	if router.ActiveCount() != 0 {
		t.Fatalf("expected 0 active modules after disable, got %d", router.ActiveCount())
	}
	code, _ = doGet("/monitor/api/tasks")
	if code != http.StatusTeapot {
		t.Fatalf("expected disabled module to stop proxying, got code=%d", code)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestRouter_SSEAbortHandlerSilenced(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack not supported", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			t.Errorf("Hijack failed: %v", err)
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
		chunk := "data: first\n\n"
		_, _ = buf.WriteString("d\r\n" + chunk + "\r\n")
		_ = buf.Flush()
		time.Sleep(15 * time.Millisecond)
		// 直接关闭连接不发送结束分块，制造 unexpected EOF
	}))
	defer upstream.Close()

	router := NewRouter(false)
	if err := router.ReloadFromModules([]models.PortalModule{
		{Key: "contract", URL: upstream.URL, Stage: models.ModuleStagePublished},
	}); err != nil {
		t.Fatalf("ReloadFromModules failed: %v", err)
	}

	var recoveryBuf, loggerBuf syncBuffer
	var mu sync.Mutex
	var recordedErrors int
	done := make(chan struct{})

	engine := gin.New()
	engine.Use(gin.LoggerWithWriter(&loggerBuf))
	engine.Use(func(c *gin.Context) {
		defer func() {
			mu.Lock()
			recordedErrors = len(c.Errors)
			mu.Unlock()
			close(done)
		}()
		c.Next()
	})
	engine.Use(gin.RecoveryWithWriter(&recoveryBuf))
	engine.NoRoute(func(c *gin.Context) {
		if !router.HandleNoRoute(c) {
			c.Status(http.StatusNotFound)
		}
	})

	portal := httptest.NewServer(engine)
	defer portal.Close()

	req, err := http.NewRequest(http.MethodGet, portal.URL+"/contract/api/events?product_id=1", nil)
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := portal.Client().Do(req)
	if err != nil {
		t.Fatalf("SSE GET failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if !strings.Contains(string(body), "data: first") {
		t.Fatalf("expected first SSE frame, got %q", string(body))
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server handler to finish")
	}

	mu.Lock()
	errsCount := recordedErrors
	mu.Unlock()
	if errsCount != 0 {
		t.Fatalf("expected 0 gin context errors, got %d", errsCount)
	}
	if recLog := recoveryBuf.String(); recLog != "" {
		t.Fatalf("expected empty recovery log, got %q", recLog)
	}
	if accessLog := loggerBuf.String(); strings.Contains(accessLog, "Error #01") {
		t.Fatalf("expected logger output without Error #01, got %q", accessLog)
	}
}

func TestRouter_SSEClearsWriteDeadline(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		accept string
		want   bool
	}{
		{"text/event-stream", true},
		{"TEXT/EVENT-STREAM", true},
		{"application/json, text/event-stream;q=0.9", true},
		{"application/json", false},
		{"", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/contract/api/events", nil)
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		if got := isSSERequest(req); got != tc.want {
			t.Errorf("isSSERequest(Accept=%q) = %v, want %v", tc.accept, got, tc.want)
		}
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming not supported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: one\n\n")
		flusher.Flush()
		time.Sleep(150 * time.Millisecond)
		_, _ = io.WriteString(w, "data: two\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()

	router := NewRouter(false)
	if err := router.ReloadFromModules([]models.PortalModule{
		{Key: "contract", URL: upstream.URL, Stage: models.ModuleStagePublished},
	}); err != nil {
		t.Fatalf("ReloadFromModules failed: %v", err)
	}

	engine := gin.New()
	engine.NoRoute(func(c *gin.Context) {
		if !router.HandleNoRoute(c) {
			c.Status(http.StatusNotFound)
		}
	})

	portal := httptest.NewUnstartedServer(engine)
	portal.Config.WriteTimeout = 80 * time.Millisecond
	portal.Start()
	defer portal.Close()

	req, err := http.NewRequest(http.MethodGet, portal.URL+"/contract/api/events", nil)
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := portal.Client().Do(req)
	if err != nil {
		t.Fatalf("SSE GET failed: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading SSE body failed: %v", err)
	}
	text := string(body)
	if !strings.Contains(text, "data: one") || !strings.Contains(text, "data: two") {
		t.Fatalf("expected both SSE frames beyond WriteTimeout, got %q", text)
	}
}

type panicRoundTripper struct {
	val any
}

func (p panicRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	panic(p.val)
}

type closeNotifyRecorder struct {
	*httptest.ResponseRecorder
}

func (r *closeNotifyRecorder) CloseNotify() <-chan bool {
	return make(chan bool)
}

func TestServeProxy_RethrowsNonAbortPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	target, _ := url.Parse("http://example.invalid")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = panicRoundTripper{val: "unexpected boom"}

	w := &closeNotifyRecorder{ResponseRecorder: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/contract/api/events", nil)

	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		serveProxy(c, proxy)
	}()

	if recovered != "unexpected boom" {
		t.Fatalf("expected non-abort panic to be rethrown, got %v", recovered)
	}
}

func TestProxyErrorLogWriter_FiltersStreamingNoise(t *testing.T) {
	var buf bytes.Buffer
	logger := newFilteredProxyErrorLogger(&buf)

	noisyMessages := []string{
		"httputil: ReverseProxy read error during body copy: unexpected EOF",
		"httputil: ReverseProxy read error during body copy: context canceled",
		"httputil: ReverseProxy read error during body copy: write tcp 127.0.0.1:8000: broken pipe",
		"httputil: ReverseProxy read error during body copy: read tcp 127.0.0.1:8091: connection reset by peer",
	}
	for _, msg := range noisyMessages {
		logger.Print(msg)
	}
	if buf.Len() != 0 {
		t.Fatalf("expected noisy streaming errors to be filtered, got %q", buf.String())
	}

	realErr := "httputil: ReverseProxy read error during body copy: tls handshake failure"
	logger.Print(realErr)
	otherErr := "proxy error: dial tcp refused"
	logger.Print(otherErr)

	got := buf.String()
	if !strings.Contains(got, realErr) || !strings.Contains(got, otherErr) {
		t.Fatalf("expected non-noise errors to be preserved, got %q", got)
	}
}
