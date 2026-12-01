package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"code-bench/models"

	"github.com/gin-gonic/gin"
)

func performUpdateMyDepartment(t *testing.T, userID *uint, payload string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/api/me/department", func(c *gin.Context) {
		if userID != nil {
			c.Set("userID", *userID)
		}
		UpdateMyDepartment(c)
	})

	req, err := http.NewRequest(http.MethodPost, "/api/me/department", bytes.NewBufferString(payload))
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestUpdateMyDepartment_InitialAndSwitch(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	user := models.User{
		Email:    "switch-dept@example.com",
		Name:     "张三",
		IsActive: true,
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("failed to create user: %v", err)
	}

	// 1. 首次无部门时自动创建并绑定部门
	w := performUpdateMyDepartment(t, &user.ID, `{"department":"平台研发部"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on initial assign, got %d: %s", w.Code, w.Body.String())
	}

	var respUser models.User
	if err := json.Unmarshal(w.Body.Bytes(), &respUser); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if respUser.Department == nil || respUser.Department.Name != "平台研发部" {
		t.Fatalf("expected department '平台研发部', got %+v", respUser.Department)
	}
	firstDeptID := respUser.Department.ID

	// 2. 相同部门幂等调用不应更换或报错
	wSame := performUpdateMyDepartment(t, &user.ID, `{"department":" 平台研发部 "}`)
	if wSame.Code != http.StatusOK {
		t.Fatalf("expected 200 on idempotent sync, got %d: %s", wSame.Code, wSame.Body.String())
	}
	var sameResp models.User
	if err := json.Unmarshal(wSame.Body.Bytes(), &sameResp); err != nil {
		t.Fatalf("failed to decode idempotent response: %v", err)
	}
	if sameResp.DepartmentID == nil || *sameResp.DepartmentID != firstDeptID {
		t.Fatalf("expected department_id %d unchanged, got %v", firstDeptID, sameResp.DepartmentID)
	}

	// 3. 中途换部门到已存在的目标部门
	targetDept := models.Department{Name: "基础架构部"}
	if err := db.Create(&targetDept).Error; err != nil {
		t.Fatalf("failed to create target department: %v", err)
	}

	wSwitch := performUpdateMyDepartment(t, &user.ID, `{"department":"基础架构部"}`)
	if wSwitch.Code != http.StatusOK {
		t.Fatalf("expected 200 on department switch, got %d: %s", wSwitch.Code, wSwitch.Body.String())
	}
	var switchedUser models.User
	if err := json.Unmarshal(wSwitch.Body.Bytes(), &switchedUser); err != nil {
		t.Fatalf("failed to decode switch response: %v", err)
	}
	if switchedUser.DepartmentID == nil || *switchedUser.DepartmentID != targetDept.ID {
		t.Fatalf("expected department_id %d, got %v", targetDept.ID, switchedUser.DepartmentID)
	}
	if switchedUser.Department == nil || switchedUser.Department.Name != "基础架构部" {
		t.Fatalf("expected department '基础架构部', got %+v", switchedUser.Department)
	}

	// 确认数据库持久化成功
	var reloaded models.User
	if err := db.Preload("Department").First(&reloaded, user.ID).Error; err != nil {
		t.Fatalf("failed to reload user: %v", err)
	}
	if reloaded.DepartmentID == nil || *reloaded.DepartmentID != targetDept.ID {
		t.Fatalf("expected persisted department_id %d, got %v", targetDept.ID, reloaded.DepartmentID)
	}

	// 4. 换部门到尚未在数据库中建立的新部门，应自动创建并切换
	wNewSwitch := performUpdateMyDepartment(t, &user.ID, `{"department":"AI 效能部"}`)
	if wNewSwitch.Code != http.StatusOK {
		t.Fatalf("expected 200 on switch to new department, got %d: %s", wNewSwitch.Code, wNewSwitch.Body.String())
	}
	var newSwitched models.User
	if err := json.Unmarshal(wNewSwitch.Body.Bytes(), &newSwitched); err != nil {
		t.Fatalf("failed to decode new switch response: %v", err)
	}
	if newSwitched.Department == nil || newSwitched.Department.Name != "AI 效能部" {
		t.Fatalf("expected department 'AI 效能部', got %+v", newSwitched.Department)
	}
}

func TestUpdateMyDepartment_ValidationAndAuth(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	// 缺少 userID 上下文 -> 401
	wNoAuth := performUpdateMyDepartment(t, nil, `{"department":"平台研发部"}`)
	if wNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when userID missing, got %d", wNoAuth.Code)
	}

	user := models.User{
		Email:    "invalid-dept@example.com",
		Name:     "李四",
		IsActive: true,
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("failed to create user: %v", err)
	}

	// 空字符串 / 纯空格 -> 400
	wEmpty := performUpdateMyDepartment(t, &user.ID, `{"department":"   "}`)
	if wEmpty.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for whitespace department, got %d", wEmpty.Code)
	}

	// 不存在的 userID -> 404
	missingID := uint(999999)
	wNotFound := performUpdateMyDepartment(t, &missingID, `{"department":"平台研发部"}`)
	if wNotFound.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing user, got %d", wNotFound.Code)
	}
}

func TestDeptDisplayPath(t *testing.T) {
	if got := deptDisplayPath(nil); got != "" {
		t.Fatalf("expected empty for nil, got %q", got)
	}
	if got := deptDisplayPath(&models.Department{Name: "系统组", DeptPath: "公司/系统组"}); got != "公司/系统组" {
		t.Fatalf("expected full dept_path, got %q", got)
	}
	if got := deptDisplayPath(&models.Department{Name: "系统组"}); got != "系统组" {
		t.Fatalf("expected fallback name, got %q", got)
	}
}

func TestDepartmentTreeCRUDAndAmbiguity_IsolatedPG(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/departments", GetDepartments)
	r.POST("/api/departments", CreateDepartment)
	r.PATCH("/api/departments/:id", UpdateDepartment)
	r.DELETE("/api/departments/:id", DeleteDepartment)

	// 1. 创建两级本地部门并验证 id_path / dept_path
	wRoot1 := httptest.NewRecorder()
	reqRoot1, _ := http.NewRequest(http.MethodPost, "/api/departments", bytes.NewBufferString(`{"name":"事业部A"}`))
	reqRoot1.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wRoot1, reqRoot1)
	if wRoot1.Code != http.StatusCreated {
		t.Fatalf("create root1 failed: %d %s", wRoot1.Code, wRoot1.Body.String())
	}
	var root1 models.Department
	_ = json.Unmarshal(wRoot1.Body.Bytes(), &root1)

	wRoot2 := httptest.NewRecorder()
	reqRoot2, _ := http.NewRequest(http.MethodPost, "/api/departments", bytes.NewBufferString(`{"name":"事业部B"}`))
	reqRoot2.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wRoot2, reqRoot2)
	var root2 models.Department
	_ = json.Unmarshal(wRoot2.Body.Bytes(), &root2)

	// 跨父级同名部门应成功创建
	c1Body, _ := json.Marshal(map[string]interface{}{"name": "测试组", "parent_id": root1.ID})
	wC1 := httptest.NewRecorder()
	reqC1, _ := http.NewRequest(http.MethodPost, "/api/departments", bytes.NewBuffer(c1Body))
	reqC1.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wC1, reqC1)
	if wC1.Code != http.StatusCreated {
		t.Fatalf("create child1 failed: %d %s", wC1.Code, wC1.Body.String())
	}
	var c1 models.Department
	_ = json.Unmarshal(wC1.Body.Bytes(), &c1)
	if c1.DeptPath != "事业部A/测试组" || c1.IDPath == "" {
		t.Fatalf("unexpected child1 paths: %+v", c1)
	}

	c2Body, _ := json.Marshal(map[string]interface{}{"name": "测试组", "parent_id": root2.ID})
	wC2 := httptest.NewRecorder()
	reqC2, _ := http.NewRequest(http.MethodPost, "/api/departments", bytes.NewBuffer(c2Body))
	reqC2.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wC2, reqC2)
	if wC2.Code != http.StatusCreated {
		t.Fatalf("create child2 failed: %d %s", wC2.Code, wC2.Body.String())
	}

	// 2. 删除含子部门的父节点应返回 409
	wDelRoot := httptest.NewRecorder()
	reqDelRoot, _ := http.NewRequest(http.MethodDelete, "/api/departments/"+jsonNumID(root1.ID), nil)
	r.ServeHTTP(wDelRoot, reqDelRoot)
	if wDelRoot.Code != http.StatusConflict {
		t.Fatalf("expected 409 when deleting parent with children, got %d: %s", wDelRoot.Code, wDelRoot.Body.String())
	}

	// 3. UpdateMyDepartment 同名歧义返回 409，完整路径精确命中
	u := models.User{Email: "ambig@example.com", Name: "歧义测试", IsActive: true}
	_ = db.Create(&u).Error
	wAmbig := performUpdateMyDepartment(t, &u.ID, `{"department":"测试组"}`)
	if wAmbig.Code != http.StatusConflict {
		t.Fatalf("expected 409 for ambiguous department name, got %d: %s", wAmbig.Code, wAmbig.Body.String())
	}
	wExact := performUpdateMyDepartment(t, &u.ID, `{"department":"事业部A/测试组"}`)
	if wExact.Code != http.StatusOK {
		t.Fatalf("expected 200 for full dept_path, got %d: %s", wExact.Code, wExact.Body.String())
	}

	// 4. iData 同步节点禁止改名，但空叶子 iData 节点允许删除；非空 iData 节点删除返回 409
	idataDept := models.Department{Name: "iData部门", DeptCode: "ID01", ExtSource: "idata", IDPath: "/99/", DeptPath: "iData部门"}
	_ = db.Create(&idataDept).Error
	wRenameIdata := httptest.NewRecorder()
	reqRename, _ := http.NewRequest(http.MethodPatch, "/api/departments/"+jsonNumID(idataDept.ID), bytes.NewBufferString(`{"name":"新名字"}`))
	reqRename.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wRenameIdata, reqRename)
	if wRenameIdata.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when renaming idata dept, got %d", wRenameIdata.Code)
	}

	// 绑定用户时不允许删除（409）
	idataUser := models.User{Email: "idata-user@example.com", Name: "同步成员", DepartmentID: &idataDept.ID, IsActive: true}
	_ = db.Create(&idataUser).Error
	wDelBusyIdata := httptest.NewRecorder()
	reqDelBusyIdata, _ := http.NewRequest(http.MethodDelete, "/api/departments/"+jsonNumID(idataDept.ID), nil)
	r.ServeHTTP(wDelBusyIdata, reqDelBusyIdata)
	if wDelBusyIdata.Code != http.StatusConflict {
		t.Fatalf("expected 409 when deleting non-empty idata dept, got %d: %s", wDelBusyIdata.Code, wDelBusyIdata.Body.String())
	}

	// 清空人员后，空 iData 叶子节点允许删除（200）
	_ = db.Delete(&idataUser).Error
	wDelIdata := httptest.NewRecorder()
	reqDelIdata, _ := http.NewRequest(http.MethodDelete, "/api/departments/"+jsonNumID(idataDept.ID), nil)
	r.ServeHTTP(wDelIdata, reqDelIdata)
	if wDelIdata.Code != http.StatusOK {
		t.Fatalf("expected 200 when deleting empty idata dept, got %d: %s", wDelIdata.Code, wDelIdata.Body.String())
	}
}

func TestParseAndRewriteScheduleTargetIDs(t *testing.T) {
	ids, ok := parseScheduleTargetIDs(`[10, 20, 30]`)
	if !ok || len(ids) != 3 || ids[0] != 10 || ids[2] != 30 {
		t.Fatalf("unexpected parsed numeric ids: %v ok=%v", ids, ok)
	}

	strIDs, okStr := parseScheduleTargetIDs(`["11", "22"]`)
	if !okStr || len(strIDs) != 2 || strIDs[0] != 11 || strIDs[1] != 22 {
		t.Fatalf("unexpected parsed string ids: %v ok=%v", strIDs, okStr)
	}

	if _, okEmpty := parseScheduleTargetIDs(`  `); okEmpty {
		t.Fatalf("expected false for empty input")
	}

	desc := map[uint]bool{12: true, 13: true}
	rewritten, changed := rewriteScheduleTargetIDs(`[12, 13, 20, 10]`, desc, 10)
	if !changed {
		t.Fatalf("expected rewritten changed=true")
	}
	if rewritten != `[10,20]` {
		t.Fatalf("expected deduplicated [10,20], got %s", rewritten)
	}

	unchanged, changedNone := rewriteScheduleTargetIDs(`[20, 30]`, desc, 10)
	if changedNone || unchanged != `[20, 30]` {
		t.Fatalf("expected unchanged output, got %s changed=%v", unchanged, changedNone)
	}
}

func TestCollapseDepartment_AndUncollapse_IsolatedPG(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/api/departments", CreateDepartment)
	r.PATCH("/api/departments/:id", UpdateDepartment)
	r.POST("/api/departments/:id/collapse", CollapseDepartment)

	l1 := models.Department{Name: "新凯来", Level: 1, DeptCode: "L1", ExtSource: "idata"}
	_ = db.Create(&l1).Error
	_ = db.Model(&l1).Updates(map[string]interface{}{"id_path": "/" + jsonNumID(l1.ID) + "/", "dept_path": "新凯来"}).Error
	_ = db.First(&l1, l1.ID).Error

	l2 := models.Department{Name: "职能支持部", ParentID: &l1.ID, Level: 2, DeptCode: "L2", ExtSource: "idata"}
	_ = db.Create(&l2).Error
	l2IDPath := l1.IDPath + jsonNumID(l2.ID) + "/"
	_ = db.Model(&l2).Updates(map[string]interface{}{"id_path": l2IDPath, "dept_path": "新凯来/职能支持部"}).Error
	_ = db.First(&l2, l2.ID).Error

	l3 := models.Department{Name: "综合组", ParentID: &l2.ID, Level: 3, DeptCode: "L3", ExtSource: "idata"}
	_ = db.Create(&l3).Error
	l3IDPath := l2IDPath + jsonNumID(l3.ID) + "/"
	_ = db.Model(&l3).Updates(map[string]interface{}{"id_path": l3IDPath, "dept_path": "新凯来/职能支持部/综合组"}).Error

	l4 := models.Department{Name: "行政小组", ParentID: &l3.ID, Level: 4, DeptCode: "L4", ExtSource: "idata"}
	_ = db.Create(&l4).Error
	l4IDPath := l3IDPath + jsonNumID(l4.ID) + "/"
	_ = db.Model(&l4).Updates(map[string]interface{}{"id_path": l4IDPath, "dept_path": "新凯来/职能支持部/综合组/行政小组"}).Error

	u1 := models.User{Email: "u1@example.com", Name: "成员1", DepartmentID: &l3.ID, IDPath: l3IDPath, DeptPath: "新凯来/职能支持部/综合组", IsActive: true}
	u2 := models.User{Email: "u2@example.com", Name: "成员2", DepartmentID: &l4.ID, IDPath: l4IDPath, DeptPath: "新凯来/职能支持部/综合组/行政小组", IsActive: true}
	_ = db.Create(&u1).Error
	_ = db.Create(&u2).Error

	repo1 := models.Repository{Name: "repo-l4", URL: "git@example.com:a/repo-l4.git", DepartmentID: &l4.ID}
	_ = db.Create(&repo1).Error

	// 1. 开启归并下级
	wCollapse := httptest.NewRecorder()
	reqCollapse, _ := http.NewRequest(http.MethodPost, "/api/departments/"+jsonNumID(l2.ID)+"/collapse", bytes.NewBufferString(`{"collapse_children":true}`))
	reqCollapse.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wCollapse, reqCollapse)
	if wCollapse.Code != http.StatusOK {
		t.Fatalf("collapse failed: %d %s", wCollapse.Code, wCollapse.Body.String())
	}

	var collapseResp struct {
		Department        models.Department `json:"department"`
		MergedDepartments int               `json:"merged_departments"`
		MovedUsers        int64             `json:"moved_users"`
		MovedRepos        int64             `json:"moved_repos"`
	}
	if err := json.Unmarshal(wCollapse.Body.Bytes(), &collapseResp); err != nil {
		t.Fatalf("decode collapse resp: %v", err)
	}
	if !collapseResp.Department.CollapseChildren || collapseResp.MergedDepartments != 2 || collapseResp.MovedUsers != 2 || collapseResp.MovedRepos != 1 {
		t.Fatalf("unexpected collapse summary: %+v", collapseResp)
	}

	// L3/L4 应已清理
	var remainDesc int64
	db.Model(&models.Department{}).Where("id IN ?", []uint{l3.ID, l4.ID}).Count(&remainDesc)
	if remainDesc != 0 {
		t.Fatalf("expected descendant departments deleted, remaining=%d", remainDesc)
	}

	// 用户与代码仓均归属至 L2
	var reloadedU2 models.User
	_ = db.First(&reloadedU2, u2.ID).Error
	if reloadedU2.DepartmentID == nil || *reloadedU2.DepartmentID != l2.ID || reloadedU2.DeptPath != "新凯来/职能支持部" || reloadedU2.IDPath != l2.IDPath {
		t.Fatalf("expected u2 moved to L2, got %+v", reloadedU2)
	}
	var reloadedRepo models.Repository
	_ = db.First(&reloadedRepo, repo1.ID).Error
	if reloadedRepo.DepartmentID == nil || *reloadedRepo.DepartmentID != l2.ID {
		t.Fatalf("expected repo moved to L2, got %+v", reloadedRepo)
	}

	// 2. 已归并节点不允许再添加或移入子部门
	wBlockedCreate := httptest.NewRecorder()
	reqBlockedCreate, _ := http.NewRequest(http.MethodPost, "/api/departments", bytes.NewBufferString(`{"name":"新子部门","parent_id":`+jsonNumID(l2.ID)+`}`))
	reqBlockedCreate.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wBlockedCreate, reqBlockedCreate)
	if wBlockedCreate.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 creating child under collapsed dept, got %d: %s", wBlockedCreate.Code, wBlockedCreate.Body.String())
	}

	otherLocal := models.Department{Name: "其他手工部门"}
	_ = db.Create(&otherLocal).Error
	wBlockedMove := httptest.NewRecorder()
	reqBlockedMove, _ := http.NewRequest(http.MethodPatch, "/api/departments/"+jsonNumID(otherLocal.ID), bytes.NewBufferString(`{"parent_id":`+jsonNumID(l2.ID)+`}`))
	reqBlockedMove.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wBlockedMove, reqBlockedMove)
	if wBlockedMove.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 moving child under collapsed dept, got %d: %s", wBlockedMove.Code, wBlockedMove.Body.String())
	}

	// 3. 取消归并后允许恢复挂载子部门
	wUncollapse := httptest.NewRecorder()
	reqUncollapse, _ := http.NewRequest(http.MethodPost, "/api/departments/"+jsonNumID(l2.ID)+"/collapse", bytes.NewBufferString(`{"collapse_children":false}`))
	reqUncollapse.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wUncollapse, reqUncollapse)
	if wUncollapse.Code != http.StatusOK {
		t.Fatalf("uncollapse failed: %d %s", wUncollapse.Code, wUncollapse.Body.String())
	}

	wAllowedCreate := httptest.NewRecorder()
	reqAllowedCreate, _ := http.NewRequest(http.MethodPost, "/api/departments", bytes.NewBufferString(`{"name":"恢复子部门","parent_id":`+jsonNumID(l2.ID)+`}`))
	reqAllowedCreate.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wAllowedCreate, reqAllowedCreate)
	if wAllowedCreate.Code != http.StatusCreated {
		t.Fatalf("expected 201 after uncollapse, got %d: %s", wAllowedCreate.Code, wAllowedCreate.Body.String())
	}
}

func jsonNumID(id uint) string {
	b, _ := json.Marshal(id)
	return string(b)
}
