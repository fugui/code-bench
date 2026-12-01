package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	commonAudit "code-common/backend/audit"
	commonModels "code-common/backend/models"

	"code-bench/database"
	"code-bench/models"
)

// ── iData (APIG 网关) 客户端 ──────────────────────────────────────────────
// 参考同事在 w3auth (Java) 中的实现：通过 APIG 网关调用 iData getBatchPersonInfo
// 接口，鉴权方式为纯请求头 (tenant_id / X-HW-ID / X-HW-APPKEY / lang)，无签名。

// IdataRequest getBatchPersonInfo 请求体。
// 查询参数支持: employee_number / uid(w3账号) / uuid / global_user_id /
// person_mail / last_name / english_name，按配置的 uid_source 选择其一。
// 注意: uid 为 w3 账号 (如 f00025639)；employee_number 必须带前导零 (如 "00025639")；
// uuid 与 SSO userinfo 的 unique_id (field_mapping.uuid) 一致，是最可靠的关联键。
type IdataRequest struct {
	UID              string `json:"uid,omitempty"`
	UUID             string `json:"uuid,omitempty"`
	EmployeeNumber   string `json:"employee_number,omitempty"`
	PersonMail       string `json:"person_mail,omitempty"`
	TenantID         string `json:"tenantId"`
	SystemPersonType string `json:"systemPersonType"`
	PageSize         string `json:"pageSize"`
	CurPage          string `json:"curPage"`
}

// IdataPersonInfo getBatchPersonInfo 返回的人员信息（仅映射业务所需字段，
// 其余字段由 json 忽略）。部门为 L1~L14 多级结构，最深层级即直属部门。
type IdataPersonInfo struct {
	UID               string `json:"uid"` // w3 账号，如 f00025639
	W3Account         string `json:"w3account"`
	EmployeeNumber    string `json:"employee_number"` // 工号，带前导零
	FullName          string `json:"full_name"`       // 中文姓名
	EnglishName       string `json:"english_name"`
	PersonMail        string `json:"person_mail"`
	DeptCode          string `json:"dept_code"`           // 直属部门编码
	DeptLevel         string `json:"dept_level"`          // 直属部门层级，如 "4"
	SystemPersonType  string `json:"system_person_type"`  // 如 EMP
	SystemPersonType2 string `json:"system_person_type2"` // 如 Employee
	PersonStatus      string `json:"person_status"`
	L1DeptCode        string `json:"l1_dept_code"`
	L1Name            string `json:"l1_name"`
	L2DeptCode        string `json:"l2_dept_code"`
	L2Name            string `json:"l2_name"`
	L3DeptCode        string `json:"l3_dept_code"`
	L3Name            string `json:"l3_name"`
	L4DeptCode        string `json:"l4_dept_code"`
	L4Name            string `json:"l4_name"`
	L5DeptCode        string `json:"l5_dept_code"`
	L5Name            string `json:"l5_name"`
	L6DeptCode        string `json:"l6_dept_code"`
	L6Name            string `json:"l6_name"`
	L7DeptCode        string `json:"l7_dept_code"`
	L7Name            string `json:"l7_name"`
	L8DeptCode        string `json:"l8_dept_code"`
	L8Name            string `json:"l8_name"`
}

// DirectDepartmentName 返回最深层级的非空部门名（即直属部门），如 "软件系统组"。
func (p *IdataPersonInfo) DirectDepartmentName() string {
	names := []string{p.L8Name, p.L7Name, p.L6Name, p.L5Name, p.L4Name, p.L3Name, p.L2Name, p.L1Name}
	for _, name := range names {
		if name != "" {
			return name
		}
	}
	return ""
}

// DepartmentPath 返回 L1→直属部门 的完整部门路径（跳过空层级），
// 如 "新凯来/装备业务一部/软件工程部/软件系统组"。
func (p *IdataPersonInfo) DepartmentPath() string {
	pairs := [][2]string{
		{p.L1DeptCode, p.L1Name}, {p.L2DeptCode, p.L2Name}, {p.L3DeptCode, p.L3Name},
		{p.L4DeptCode, p.L4Name}, {p.L5DeptCode, p.L5Name}, {p.L6DeptCode, p.L6Name},
		{p.L7DeptCode, p.L7Name}, {p.L8DeptCode, p.L8Name},
	}
	var parts []string
	for _, pair := range pairs {
		if pair[1] != "" {
			parts = append(parts, pair[1])
		}
	}
	return strings.Join(parts, "/")
}

// IdataResponse getBatchPersonInfo 响应外层信封
type IdataResponse struct {
	Status   *int           `json:"status"`
	Message  string         `json:"message"`
	Data     IdataData      `json:"data"`
	PageInfo map[string]any `json:"pageInfo"`
}

// IdataData 响应 data 段
type IdataData struct {
	Result []IdataPersonInfo `json:"result"`
}

// IdataQueryResult 一次查询的完整结果
type IdataQueryResult struct {
	Records    []IdataPersonInfo
	HTTPStatus int
	Status     *int
	Message    string
	TraceID    string
}

// IdataError iData 调用异常（含 HTTP 状态、业务 status 与 TraceId，便于排障对齐）
type IdataError struct {
	HTTPStatus int
	Status     *int
	TraceID    string
	Message    string
	Err        error
}

func (e *IdataError) Error() string {
	msg := fmt.Sprintf("idata error: http=%d", e.HTTPStatus)
	if e.Status != nil {
		msg += fmt.Sprintf(" status=%d", *e.Status)
	}
	if e.TraceID != "" {
		msg += " traceId=" + e.TraceID
	}
	msg += " msg=" + e.Message
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *IdataError) Unwrap() error { return e.Err }

// IdataClient iData 接口调用客户端
type IdataClient struct {
	httpClient *http.Client
	cfg        models.OrgAuthConfig
}

// NewIdataClient 按配置构建客户端（超时来自 org_auth 配置，默认 5s/30s）
func NewIdataClient(cfg models.OrgAuthConfig) *IdataClient {
	connectTimeout := cfg.ConnectTimeout
	if connectTimeout <= 0 {
		connectTimeout = 5 * time.Second
	}
	readTimeout := cfg.ReadTimeout
	if readTimeout <= 0 {
		readTimeout = 30 * time.Second
	}
	return &IdataClient{
		httpClient: &http.Client{
			Timeout: connectTimeout + readTimeout,
			Transport: &http.Transport{
				ResponseHeaderTimeout: readTimeout,
			},
		},
		cfg: cfg,
	}
}

// BuildURL 拼接 getBatchPersonInfo 完整地址：
// https://apig.hieds.net/api/idata/hr/v2/projects/{projectId}/getBatchPersonInfo
func (cl *IdataClient) BuildURL() string {
	base := strings.TrimRight(cl.cfg.BaseURL, "/")
	path := cl.cfg.PersonInfoPath
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return base + strings.ReplaceAll(path, "{projectId}", cl.cfg.ProjectID)
}

// QueryPerson 按指定查询字段 (employee_number / uid / person_mail) 调用 iData 查询人员信息
func (cl *IdataClient) QueryPerson(ctx context.Context, idField, id string) (*IdataQueryResult, error) {
	appKey := cl.cfg.ResolveAppKey()
	if appKey == "" {
		return nil, &IdataError{Message: "org_auth app_key is not configured"}
	}

	pageSize := cl.cfg.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	curPage := cl.cfg.CurPage
	if curPage <= 0 {
		curPage = 1
	}

	reqBody := IdataRequest{
		TenantID:         cl.cfg.TenantID,
		SystemPersonType: cl.cfg.SystemPersonType,
		PageSize:         fmt.Sprintf("%d", pageSize),
		CurPage:          fmt.Sprintf("%d", curPage),
	}
	switch idField {
	case "employee_number":
		reqBody.EmployeeNumber = id
	case "uuid":
		reqBody.UUID = id
	case "person_mail":
		reqBody.PersonMail = id
	default: // "uid" (w3 账号)
		reqBody.UID = id
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, &IdataError{Message: "marshal request failed", Err: err}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cl.BuildURL(), bytes.NewReader(payload))
	if err != nil {
		return nil, &IdataError{Message: "build request failed", Err: err}
	}
	// 与 w3auth 实现保持一致的请求头
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("tenant_id", cl.cfg.TenantID) // 租户 ID
	req.Header.Set("X-HW-ID", cl.cfg.ProjectID)  // 项目 ID
	req.Header.Set("X-HW-APPKEY", appKey)        // 接口授权 Key
	req.Header.Set("lang", cl.cfg.Lang)          // 语言

	resp, err := cl.httpClient.Do(req)
	if err != nil {
		return nil, &IdataError{Message: "request idata failed", Err: err}
	}
	defer resp.Body.Close()

	traceID := firstHeader(resp.Header, "Trace-Id", "X-Trace-Id")
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, &IdataError{HTTPStatus: resp.StatusCode, TraceID: traceID, Message: "read response failed", Err: err}
	}

	if resp.StatusCode != http.StatusOK {
		return nil, &IdataError{HTTPStatus: resp.StatusCode, TraceID: traceID, Message: strings.TrimSpace(string(body))}
	}

	var parsed IdataResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, &IdataError{HTTPStatus: resp.StatusCode, TraceID: traceID, Message: "invalid idata response", Err: err}
	}
	if parsed.Status == nil || *parsed.Status != 200 {
		return nil, &IdataError{HTTPStatus: resp.StatusCode, Status: parsed.Status, TraceID: traceID, Message: parsed.Message}
	}

	records := parsed.Data.Result
	if records == nil {
		records = []IdataPersonInfo{}
	}
	return &IdataQueryResult{
		Records:    records,
		HTTPStatus: resp.StatusCode,
		Status:     parsed.Status,
		Message:    parsed.Message,
		TraceID:    traceID,
	}, nil
}

func firstHeader(h http.Header, names ...string) string {
	for _, name := range names {
		if v := h.Get(name); strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ── SSO 登录时的部门自动同步 ─────────────────────────────────────────────

// extractEmployeeNumber 从 SSO cn 字段值（如 "fugui 00025639"）中提取末尾的纯数字工号。
// 若本身就是纯数字则原样返回；无法提取时返回空串。
func extractEmployeeNumber(cnValue string) string {
	fields := strings.Fields(strings.TrimSpace(cnValue))
	if len(fields) == 0 {
		return ""
	}
	last := fields[len(fields)-1]
	for _, r := range last {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return last
}

// matchAny 判断 value 是否在白名单中；白名单为空视为不限制。
func matchAny(value string, whitelist []string) bool {
	if len(whitelist) == 0 {
		return true
	}
	for _, v := range whitelist {
		if v == value {
			return true
		}
	}
	return false
}

// resolveOrgAuthIdentity 按配置的 uid_source 从 SSO 回调字段中解析 iData 查询标识，
// 返回 (查询字段, 值)。查询字段映射:
//   - unique_id   → uuid    (SSO uuid 与 iData uuid 一致，最可靠)
//   - employee_id → employee_number (SSO cn 字段为 "姓名 工号"，会自动提取末尾工号)
//   - email       → person_mail
//
// 配置的首选来源取不到值时按 unique_id → employee_id → email 兜底。
func resolveOrgAuthIdentity(source, employeeID, uniqueID, email string) (string, string) {
	type candidate struct {
		field string
		value string
	}
	empNum := extractEmployeeNumber(employeeID)
	var ordered []candidate
	switch strings.TrimSpace(source) {
	case "employee_id":
		ordered = []candidate{{"employee_number", empNum}, {"uuid", uniqueID}, {"person_mail", email}}
	case "email":
		ordered = []candidate{{"person_mail", email}, {"uuid", uniqueID}, {"employee_number", empNum}}
	default: // "unique_id"
		ordered = []candidate{{"uuid", uniqueID}, {"employee_number", empNum}, {"person_mail", email}}
	}
	for _, cand := range ordered {
		if strings.TrimSpace(cand.value) != "" {
			return cand.field, strings.TrimSpace(cand.value)
		}
	}
	return "", ""
}

// syncDepartmentFromOrgAuth SSO 登录成功后自动同步用户部门：
// 查 iData → 提取部门 → upsert 本地 departments → 更新 users.department_id。
// 任何失败仅记录日志并写审计，不阻塞登录流程。
func syncDepartmentFromOrgAuth(userID uint, employeeID, uniqueID, email string) {
	cfg := models.AppConfig.Auth.OrgAuth
	if !cfg.Enabled || (cfg.SyncOnLogin != nil && !*cfg.SyncOnLogin) {
		return
	}
	idField, idValue := resolveOrgAuthIdentity(cfg.UIDSource, employeeID, uniqueID, email)
	if idValue == "" {
		return
	}

	timeout := cfg.ConnectTimeout + cfg.ReadTimeout
	if timeout <= 0 {
		timeout = 35 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	client := NewIdataClient(cfg)
	result, err := client.QueryPerson(ctx, idField, idValue)
	if err != nil {
		log.Printf("[OrgAuth] iData query failed for %s=%s: %v", idField, idValue, err)
		auditName := email
		if auditName == "" {
			auditName = idValue
		}
		writeOrgAuthAudit(userID, auditName, "iData 查询失败: "+err.Error())
		return
	}
	if len(result.Records) == 0 {
		log.Printf("[OrgAuth] iData returned no records for %s=%s traceId=%s", idField, idValue, result.TraceID)
		return
	}

	record := result.Records[0]
	// 人员类型白名单过滤（ADR-02）；离职过滤不需要：P0-V1 已核实接口不返回离职人员
	if !matchAny(record.SystemPersonType, cfg.FormalTypeValues) ||
		!matchAny(record.SystemPersonType2, cfg.FormalType2Values) {
		log.Printf("[OrgAuth] person type filtered out (%s/%s) for %s=%s, skip sync",
			record.SystemPersonType, record.SystemPersonType2, idField, idValue)
		return
	}
	deptName := record.DirectDepartmentName()
	if strings.TrimSpace(deptName) == "" {
		log.Printf("[OrgAuth] iData record has no department name, traceId=%s", result.TraceID)
		return
	}

	var user models.User
	if err := database.DB.First(&user, userID).Error; err != nil {
		log.Printf("[OrgAuth] user %d not found: %v", userID, err)
		return
	}
	auditName := user.Name
	if auditName == "" {
		auditName = user.Email
	}
	log.Printf("[OrgAuth] iData hit: %s <%s>, department path=%q", record.FullName, record.PersonMail, record.DepartmentPath())

	var dept models.Department
	if err := database.DB.Where("name = ?", deptName).First(&dept).Error; err != nil {
		dept = models.Department{Name: deptName}
		if err := database.DB.Create(&dept).Error; err != nil {
			log.Printf("[OrgAuth] failed to create department %q: %v", deptName, err)
			return
		}
	}

	if user.DepartmentID != nil && *user.DepartmentID == dept.ID {
		return // 部门未变化
	}
	oldDeptName := ""
	if user.DepartmentID != nil {
		var oldDept models.Department
		if err := database.DB.First(&oldDept, *user.DepartmentID).Error; err == nil {
			oldDeptName = oldDept.Name
		}
	}
	if err := database.DB.Model(&models.User{}).Where("id = ?", userID).Update("department_id", dept.ID).Error; err != nil {
		log.Printf("[OrgAuth] failed to update user %d department: %v", userID, err)
		return
	}
	log.Printf("[OrgAuth] synced department for user %d: %q -> %q (source=iData)", userID, oldDeptName, deptName)
	writeOrgAuthAudit(userID, auditName, fmt.Sprintf("%s -> %s", oldDeptName, deptName))
}

// writeOrgAuthAudit 后台协程中直接投递审计记录（无法复用基于 gin.Context 的
// SetAuditContext，故直接组装 SysAuditLog 并 Push）
func writeOrgAuthAudit(userID uint, username, detail string) {
	commonAudit.Push(&commonModels.SysAuditLog{
		UserID:        userID,
		Username:      username,
		UserRole:      "system",
		Service:       "bench",
		RequestPath:   "/api/oauth2/callback",
		RequestMethod: "SSO",
		Module:        "user",
		Action:        "sync_department",
		Level:         commonModels.AuditLevelP2,
		Summary:       fmt.Sprintf("用户 [%s] 部门自动同步 (iData): %s", username, detail),
		TargetType:    "user",
		TargetID:      fmt.Sprintf("%d", userID),
		TargetName:    username,
		StatusCode:    http.StatusOK,
	})
}
