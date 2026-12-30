package qr

import (
	"encoding/json"
	"time"
)

// 应用宝订阅通道属性帧使用的官方客户端版本与设备画像
// （与 fushentaishi 上应用宝 5.10.8300.6980 / main 5.10.83.10 的 env_info 对齐）。
// 硬件字段与 snowflake 登记画像共用 buildAppstoreQimeiProfileData(guid)，
// 同一账号的注册画像与周期心跳属性帧不会再出现两套互相矛盾的硬件信息。
func appstoreAttributePayload(guid, qimei string, now time.Time) string {
	_ = now
	prof := buildAppstoreQimeiProfileData(guid)
	payload := map[string]any{
		"attr": map[string]any{
			"env_info": map[string]any{
				"abox_version":             "5.10.1399.1196",
				"androws_version":          "5.10.8300.6980",
				"architecture":             "x64",
				"architecture_machine":     "x64",
				"client_type":              0,
				"cpu_core_number":          prof.CPU.Threads,
				"cpu_model":                prof.CPU.Name,
				"cpu_vendor":               prof.CPU.Vendor,
				"directx_version":          "",
				"graphics_model":           prof.GPU.Name,
				"graphics_vendor":          prof.GPU.Vendor,
				"guid":                     guid,
				"hyperv_env_state":         1,
				"hyperv_fix_reboot_state":  -2,
				"hyperv_state":             1,
				"image_version":            "5.10.8300.3027",
				"is_auto_pre_download":     1,
				"is_open_market":           1,
				"is_support_hyperv":        1,
				"locale":                   "zh-CN",
				"login_openid":             "",
				"login_type":               "",
				"main_version":             "5.10.83.10",
				"max_disk_size":            prof.Disk.Bytes,
				"media_channel":            "2100100012",
				"oem_type":                 0,
				"physical_cpu_core_number": prof.CPU.Cores,
				"physical_memory":          prof.MemoryGB,
				"qimei":                    qimei,
				"region":                   "CN",
				"system_version":           prof.OS.Build,
				"vt_state":                 1,
				"yyb_install_time":         prof.InstallUnix,
				"yyb_open_time":            0,
			},
			"ext_info":            map[string]any{"cmd_attr": `{"window_status":"1"}`},
			"installed_game_list": []any{},
			"running_game_list":   []any{},
		},
		"guid": guid,
		"type": 5,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return string(data)
}
