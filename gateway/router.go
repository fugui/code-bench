package gateway

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"code-bench/models"
	commonAudit "code-common/backend/audit"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type moduleProxyEntry struct {
	key    string
	target *url.URL
	proxy  *httputil.ReverseProxy
	stage  string
}

type gatewaySnapshot struct {
	byKey map[string]*moduleProxyEntry
}

// Router 是基于 atomic.Pointer 无锁快照的热更新动态反向代理引擎（ADR-04 4.3）。
type Router struct {
	snapshot atomic.Pointer[gatewaySnapshot]
	ginLog   bool
}

func NewRouter(ginLog bool) *Router {
	r := &Router{ginLog: ginLog}
	r.snapshot.Store(&gatewaySnapshot{byKey: map[string]*moduleProxyEntry{}})
	return r
}

// ReloadFromDB 从 portal_modules 表加载全部非 disabled 模块并原子替换路由快照。
func (r *Router) ReloadFromDB(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	var modules []models.PortalModule
	if err := db.Where("stage <> ?", models.ModuleStageDisabled).Find(&modules).Error; err != nil {
		return err
	}
	return r.ReloadFromModules(modules)
}

// proxyErrorLogWriter 过滤反向代理流式响应中断时产生的常规断连噪音日志。
type proxyErrorLogWriter struct {
	out io.Writer
}

func (w *proxyErrorLogWriter) Write(p []byte) (int, error) {
	msg := string(p)
	if strings.Contains(msg, "httputil: ReverseProxy read error during body copy:") &&
		(strings.Contains(msg, "unexpected EOF") ||
			strings.Contains(msg, "context canceled") ||
			strings.Contains(msg, "broken pipe") ||
			strings.Contains(msg, "connection reset by peer")) {
		return len(p), nil
	}
	out := w.out
	if out == nil {
		out = log.Writer()
	}
	return out.Write(p)
}

func newFilteredProxyErrorLogger(out io.Writer) *log.Logger {
	return log.New(&proxyErrorLogWriter{out: out}, "", log.LstdFlags)
}

func isSSERequest(req *http.Request) bool {
	return strings.Contains(strings.ToLower(req.Header.Get("Accept")), "text/event-stream")
}

// serveProxy 就地静默拦截 ReverseProxy 在流式拷贝中断时抛出的 http.ErrAbortHandler，
// 避免其冒泡到 Gin Recovery 被打印为错误堆栈并写入 c.Errors（Error #01）。
func serveProxy(c *gin.Context, proxy *httputil.ReverseProxy) {
	defer func() {
		if rec := recover(); rec != nil {
			if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				c.Abort()
				return
			}
			panic(rec)
		}
	}()
	proxy.ServeHTTP(c.Writer, c.Request)
}

// ReloadFromModules 使用给定模块切片构造新快照并原子替换。
func (r *Router) ReloadFromModules(modules []models.PortalModule) error {
	nextMap := make(map[string]*moduleProxyEntry, len(modules))
	for _, m := range modules {
		if m.Stage == models.ModuleStageDisabled {
			continue
		}
		key := strings.TrimSpace(strings.ToLower(m.Key))
		if key == "" {
			continue
		}
		target, err := url.Parse(strings.TrimSpace(m.URL))
		if err != nil || target.Host == "" {
			log.Printf("[Gateway] Skipping module %q with invalid URL %q: %v", key, m.URL, err)
			continue
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		modKey := key
		proxy.ErrorLog = newFilteredProxyErrorLogger(nil)
		proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, proxyErr error) {
			if errors.Is(proxyErr, context.Canceled) || strings.Contains(proxyErr.Error(), "context canceled") {
				return
			}
			log.Printf("[Proxy Error] module=%s path=%s err=%v", modKey, req.URL.Path, proxyErr)
			w.WriteHeader(http.StatusBadGateway)
		}
		nextMap[key] = &moduleProxyEntry{
			key:    key,
			target: target,
			proxy:  proxy,
			stage:  m.Stage,
		}
	}
	r.snapshot.Store(&gatewaySnapshot{byKey: nextMap})
	return nil
}

// ActiveCount 返回当前活跃代理模块数量（供测试与诊断）。
func (r *Router) ActiveCount() int {
	snap := r.snapshot.Load()
	if snap == nil {
		return 0
	}
	return len(snap.byKey)
}

// splitModulePath 将 "/monitor/api/tasks" 拆分为 ("monitor", "/api/tasks")。
func splitModulePath(rawPath string) (string, string) {
	if !strings.HasPrefix(rawPath, "/") {
		return "", ""
	}
	trimmed := rawPath[1:]
	if trimmed == "" {
		return "", ""
	}
	idx := strings.IndexByte(trimmed, '/')
	if idx < 0 {
		return strings.ToLower(trimmed), ""
	}
	return strings.ToLower(trimmed[:idx]), trimmed[idx:]
}

// IsAllowedProxySubpath 严格执行精确子路径白名单（ADR-04 4.3.2），保护 SPA F5 刷新不被反代劫持。
func IsAllowedProxySubpath(rest string) bool {
	if rest == "/api" || strings.HasPrefix(rest, "/api/") {
		return true
	}
	if rest == "/v1" || strings.HasPrefix(rest, "/v1/") {
		return true
	}
	if strings.HasPrefix(rest, "/assets/") {
		return true
	}
	if rest == "/remoteEntry.js" {
		return true
	}
	return false
}

// HandleNoRoute 挂载至 commonServer.Options.ExtraNoRoute。
// 命中活跃模块且满足精确子路径白名单时执行透明反向代理并返回 true；否则返回 false 交由 SPA fallback 接管。
func (r *Router) HandleNoRoute(c *gin.Context) bool {
	snap := r.snapshot.Load()
	if snap == nil || len(snap.byKey) == 0 {
		return false
	}

	key, rest := splitModulePath(c.Request.URL.Path)
	if key == "" {
		return false
	}
	entry, ok := snap.byKey[key]
	if !ok {
		return false
	}
	if !IsAllowedProxySubpath(rest) {
		return false
	}

	// 反向代理微服务请求，由目标微服务自身审计中间件负责记录，bench 网关层跳过
	commonAudit.Skip(c)
	if isSSERequest(c.Request) {
		// 清除 http.Server.WriteTimeout，避免网关每 120s 主动截断 SSE 长连接
		rc := http.NewResponseController(c.Writer)
		if err := rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
			log.Printf("[Gateway] Failed to clear write deadline for SSE request %s: %v", c.Request.URL.Path, err)
		}
	}
	if r.ginLog {
		log.Printf("[Proxy] Forwarding request %s %s to %s", c.Request.Method, c.Request.URL.Path, entry.key)
	}
	serveProxy(c, entry.proxy)
	return true
}
