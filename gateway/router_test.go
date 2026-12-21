package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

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
