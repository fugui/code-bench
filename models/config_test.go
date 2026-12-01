package models

import (
	"testing"
	"time"
)

func TestGateModuleSuperAdminOnly(t *testing.T) {
	// 验证 knownModules 中 gate 默认被标记为 SuperAdminOnly
	gateMod, ok := knownModules["gate"]
	if !ok {
		t.Fatalf("expected knownModules to contain gate")
	}
	if !gateMod.SuperAdminOnly {
		t.Errorf("expected gate module SuperAdminOnly to be true, got false")
	}

	// 验证 buildModuleMeta 正确传递 SuperAdminOnly
	item := GatewayItem{
		URL: "http://127.0.0.1:8088",
	}
	meta := buildModuleMeta("gate", item)
	if !meta.SuperAdminOnly {
		t.Errorf("expected buildModuleMeta for gate to have SuperAdminOnly true")
	}

	// 验证自定义 GatewayItem 显式指定 SuperAdminOnly
	customItem := GatewayItem{
		URL:            "http://127.0.0.1:9999",
		Title:          "Custom Gate",
		SuperAdminOnly: true,
	}
	customMeta := buildModuleMeta("custom", customItem)
	if !customMeta.SuperAdminOnly {
		t.Errorf("expected custom module with SuperAdminOnly true to have SuperAdminOnly true")
	}
}

func TestModuleOrderAndSorting(t *testing.T) {
	// 1. 验证已知模块有默认 Order，且 shield < pipeline < pdm < gate < proto
	if knownModules["shield"].Order >= knownModules["pipeline"].Order {
		t.Errorf("expected shield order < pipeline order")
	}
	if knownModules["pipeline"].Order >= knownModules["pdm"].Order {
		t.Errorf("expected pipeline order < pdm order")
	}
	if knownModules["pdm"].Order >= knownModules["gate"].Order {
		t.Errorf("expected pdm order < gate order")
	}

	// 2. 验证自定义 Order 可以覆盖默认 Order
	itemWithCustomOrder := GatewayItem{
		URL:   "http://127.0.0.1:8080",
		Order: 99,
	}
	meta := buildModuleMeta("shield", itemWithCustomOrder)
	if meta.Order != 99 {
		t.Errorf("expected meta.Order to be 99, got %d", meta.Order)
	}

	// 3. 验证未指定 Order 的自定义模块默认 Order 为 100
	customUnknown := GatewayItem{
		URL: "http://127.0.0.1:8099",
	}
	unknownMeta := buildModuleMeta("custom_app", customUnknown)
	if unknownMeta.Order != 100 {
		t.Errorf("expected unknown module default order to be 100, got %d", unknownMeta.Order)
	}

	// 4. 验证 GetActiveModules 稳定排序
	// 备份现有 AppConfig.Gateways
	origGateways := AppConfig.Gateways
	defer func() {
		AppConfig.Gateways = origGateways
	}()

	AppConfig.Gateways = map[string]GatewayItem{
		"contract": {
			URL:   "http://127.0.0.1:8091",
			Order: 5, // 设为 5，比 shield (10) 更小，应当排在第一位
		},
		"shield": {
			URL: "http://127.0.0.1:8080",
			// 继承默认 Order: 10
		},
		"pdm": {
			URL:   "http://127.0.0.1:8085",
			Order: 15, // 显式调整为 15
		},
		"pipeline": {
			URL: "http://127.0.0.1:8082",
			// 继承默认 Order: 20
		},
		"beta_mod": {
			URL:   "http://127.0.0.1:8092",
			Order: 200,
		},
		"alpha_mod": {
			URL:   "http://127.0.0.1:8093",
			Order: 200, // 相同 Order: 200，应当按 key 字母排序 (alpha_mod < beta_mod)
		},
	}

	// 多次调用 GetActiveModules 验证结果严格稳定
	expectedKeys := []string{"contract", "shield", "pdm", "pipeline", "alpha_mod", "beta_mod"}
	for run := 0; run < 10; run++ {
		active := GetActiveModules()
		if len(active) != len(expectedKeys) {
			t.Fatalf("run %d: expected %d modules, got %d", run, len(expectedKeys), len(active))
		}
		for i, expectedKey := range expectedKeys {
			if active[i].Key != expectedKey {
				t.Errorf("run %d: index %d expected key %s, got %s", run, i, expectedKey, active[i].Key)
			}
		}
	}
}

func TestModuleDefaultPinned(t *testing.T) {
	// 1. 验证内置模块默认钉选状态
	if !knownModules["shield"].DefaultPinned {
		t.Errorf("expected shield DefaultPinned to be true")
	}
	if !knownModules["pipeline"].DefaultPinned {
		t.Errorf("expected pipeline DefaultPinned to be true")
	}
	if !knownModules["pdm"].DefaultPinned {
		t.Errorf("expected pdm DefaultPinned to be true")
	}
	if knownModules["gate"].DefaultPinned {
		t.Errorf("expected gate DefaultPinned to be false")
	}
	if knownModules["proto"].DefaultPinned {
		t.Errorf("expected proto DefaultPinned to be false")
	}

	// 2. 验证未知模块默认 DefaultPinned 为 false
	unknownItem := GatewayItem{
		URL: "http://127.0.0.1:8099",
	}
	unknownMeta := buildModuleMeta("custom_app", unknownItem)
	if unknownMeta.DefaultPinned {
		t.Errorf("expected unknown module DefaultPinned to be false")
	}

	// 3. 验证 GatewayItem 显式设置 DefaultPinned 覆盖
	trueVal := true
	falseVal := false
	customPinnedItem := GatewayItem{
		URL:           "http://127.0.0.1:8099",
		DefaultPinned: &trueVal,
	}
	customPinnedMeta := buildModuleMeta("custom_app", customPinnedItem)
	if !customPinnedMeta.DefaultPinned {
		t.Errorf("expected custom module with DefaultPinned:true to have DefaultPinned true")
	}

	overrideShieldItem := GatewayItem{
		URL:           "http://127.0.0.1:8080",
		DefaultPinned: &falseVal,
	}
	overrideShieldMeta := buildModuleMeta("shield", overrideShieldItem)
	if overrideShieldMeta.DefaultPinned {
		t.Errorf("expected shield with DefaultPinned:false to have DefaultPinned false")
	}
}

func TestOrgAuthConfig_ResolveAppKeyAndDefaults(t *testing.T) {
	// 1. ResolveAppKey 优先读取环境变量，未设置时回退到 app_key 明文
	t.Setenv("TEST_ORG_AUTH_APP_KEY", "secret-from-env")
	cfg := OrgAuthConfig{
		AppKey:    "secret-inline",
		AppKeyEnv: "TEST_ORG_AUTH_APP_KEY",
	}
	if got := cfg.ResolveAppKey(); got != "secret-from-env" {
		t.Fatalf("expected app key from env, got %q", got)
	}

	cfgMissingEnv := OrgAuthConfig{
		AppKey:    "secret-inline",
		AppKeyEnv: "TEST_ORG_AUTH_APP_KEY_MISSING",
	}
	if got := cfgMissingEnv.ResolveAppKey(); got != "secret-inline" {
		t.Fatalf("expected fallback inline app key, got %q", got)
	}

	// 2. applyDefaults 填充 OrgAuth 默认值
	origAuth := AppConfig.Auth
	origGateways := AppConfig.Gateways
	defer func() {
		AppConfig.Auth = origAuth
		AppConfig.Gateways = origGateways
	}()

	AppConfig.Auth.OrgAuth = OrgAuthConfig{
		Enabled: true,
	}
	applyDefaults()

	orgCfg := AppConfig.Auth.OrgAuth
	if orgCfg.PersonInfoPath != "/idata/hr/v2/projects/{projectId}/getBatchPersonInfo" {
		t.Errorf("unexpected default PersonInfoPath: %q", orgCfg.PersonInfoPath)
	}
	if orgCfg.Lang != "zh_CN" {
		t.Errorf("unexpected default Lang: %q", orgCfg.Lang)
	}
	if orgCfg.UIDSource != "unique_id" {
		t.Errorf("unexpected default UIDSource: %q", orgCfg.UIDSource)
	}
	if orgCfg.SystemPersonType != "1" {
		t.Errorf("unexpected default SystemPersonType: %q", orgCfg.SystemPersonType)
	}
	if orgCfg.PageSize != 20 || orgCfg.CurPage != 1 {
		t.Errorf("unexpected pagination defaults: pageSize=%d curPage=%d", orgCfg.PageSize, orgCfg.CurPage)
	}
	if orgCfg.ConnectTimeout != 5*time.Second || orgCfg.ReadTimeout != 30*time.Second {
		t.Errorf("unexpected timeout defaults: connect=%v read=%v", orgCfg.ConnectTimeout, orgCfg.ReadTimeout)
	}
	if orgCfg.SyncWaitTimeout != 1500*time.Millisecond || orgCfg.EffectiveSyncWaitTimeout() != 1500*time.Millisecond {
		t.Errorf("unexpected SyncWaitTimeout default: %v", orgCfg.SyncWaitTimeout)
	}
	if !orgCfg.ShouldSyncOnLogin() || !orgCfg.ShouldResolveLeader() || orgCfg.AutoReassignRepos {
		t.Errorf("unexpected boolean defaults: sync=%v leader=%v reassign=%v",
			orgCfg.ShouldSyncOnLogin(), orgCfg.ShouldResolveLeader(), orgCfg.AutoReassignRepos)
	}
}

func TestConfigExample_OrgAuthIndentationAndFields(t *testing.T) {
	origConfig := AppConfig
	defer func() { AppConfig = origConfig }()
	AppConfig = Config{}

	if err := LoadConfig("../config.yaml.example"); err != nil {
		t.Fatalf("LoadConfig(../config.yaml.example) failed: %v", err)
	}
	org := AppConfig.Auth.OrgAuth
	if org.BaseURL != "https://apig.hieds.net/api/" {
		t.Fatalf("expected auth.org_auth.base_url parsed (check YAML indentation), got %q", org.BaseURL)
	}
	if org.UIDSource != "unique_id" {
		t.Errorf("expected uid_source='unique_id', got %q", org.UIDSource)
	}
	if org.SyncWaitTimeout != 1500*time.Millisecond {
		t.Errorf("expected sync_wait_timeout=1500ms, got %v", org.SyncWaitTimeout)
	}
	if !org.ShouldResolveLeader() || org.AutoReassignRepos {
		t.Errorf("unexpected leader/reassign flags: resolve_leader=%v auto_reassign=%v", org.ShouldResolveLeader(), org.AutoReassignRepos)
	}
}
