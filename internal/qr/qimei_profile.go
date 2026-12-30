package qr

// 应用宝 PC 端设备画像构造与 qimei36 签发编排。
//
// 明文 protobuf 结构逆向自 qimei.dll 5.1.4.3 原生 cpt=1 注册请求
//（2046 字节真实样本，2026-12-19 截获），外层两个子消息：
//
//	field 1 请求头:
//	  1  varint  cpt（PC 渠道为 1）
//	  2  string  当前毫秒时间戳 + 16 位十六进制随机串（29 字节）
//	  3  varint  平台，PC = 3
//	  4  string  app_key（0WIN0GIA035UNMF7）
//	  5  string  灯塔 SDK 版本（5.1.4.3）
//	  6  string  宿主程序版本
//	  7  string  系统描述（"Windows Windows 10 Pro,level 10.0.26300"）
//	  8  string  OEM 厂商占位
//	  9  string  空
//	  10 string  设备 guid（32 位十六进制，账号独立）
//	  11 string  宿主进程名
//	  12 string  网络类型（net_6）
//	  13 varint  固定 1
//
//	field 2 设备画像（Windows 硬件与系统遥测，字段 1-55，全部字符串，
//	除 49 为 varint）：
//	  1   主机名            2   宿主程序完整路径
//	  3   "0"               4   计算机名
//	  5   系统制造商        6   架构（AMD64）
//	  7   CPU 品牌串        8   CPU family
//	  9   CPU model hex     10  系统安装时间
//	  11  主板厂商          12  主板型号
//	  13  BIOS 厂商         14  BIOS 版本
//	  15  BIOS 日期         16  键盘布局
//	  17  时区名            18  物理内存字节数
//	  19  虚拟内存字节数    20  首网卡 MAC（12 位）
//	  21  卷 GUID           22  磁盘型号
//	  23  磁盘固件版本      24  CPU 名称
//	  25  CPU 特征 ID       26  Windows 产品 ID
//	  27  MachineGuid       28  UUID
//	  29  序列号占位        30  SMBIOS UUID
//	  32  32 位大写十六进制 33/34 UUID
//	  35  时间              36  事件日志摘要（id,timestamp;…）
//	  38  "0"               40  "0"
//	  41  磁盘总字节数      42  网卡列表（name,type,mac;…）
//	  43  磁盘总线描述      44  数字串
//	  45  k1-k6 时间戳      48  局域网 IP
//	  49  varint 2          50  浏览器/GPU 遥测 JSON
//	  54  "{}"              55  "{}"
//
// 响应 protobuf：field 1 = qimei36（36 位十六进制，PC 型第 25-28 位为
// "3000"），field 2 = guid 回显（请求头 1.10 填 guid 时服务端完成绑定），
// field 3 = 56 位十六进制设备令牌。
//
// 画像策略（fork 风控加固）：
//   - 使用整机配置模板，CPU/主板/BIOS/内存/磁盘/GPU/系统成套匹配，不再让互斥字段独立随机；
//   - 同一 guid 的注册画像与订阅 type=5 属性帧共用同一份 qimeiDeviceProfile，硬件信息一致；
//   - 网卡 MAC 使用真实 OUI 前缀，UUID/SMBIOS UUID 同源，卷 GUID 使用标准格式；
//   - 事件日志、k 时间戳、最后启动时间均落在系统安装之后，BIOS 日期不晚于安装时间；
//   - 主机名按 guid 随机生成，扩大硬件/系统组合熵，避免多账号共用固定画像池结果。

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// 最小 protobuf wire 编解码
// ---------------------------------------------------------------------------

func qimeiAppendVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func qimeiAppendFieldBytes(b []byte, num int, val []byte) []byte {
	b = qimeiAppendVarint(b, uint64(num)<<3|2)
	b = qimeiAppendVarint(b, uint64(len(val)))
	return append(b, val...)
}

func qimeiAppendFieldString(b []byte, num int, s string) []byte {
	return qimeiAppendFieldBytes(b, num, []byte(s))
}

func qimeiAppendFieldVarint(b []byte, num int, v uint64) []byte {
	b = qimeiAppendVarint(b, uint64(num)<<3|0)
	return qimeiAppendVarint(b, v)
}

func qimeiAppendFieldMessage(b []byte, num int, msg []byte) []byte {
	return qimeiAppendFieldBytes(b, num, msg)
}

type qimeiPBField struct {
	Num    int
	Wire   byte
	Varint uint64
	Bytes  []byte
}

func qimeiParseFields(data []byte) ([]qimeiPBField, error) {
	var fields []qimeiPBField
	i := 0
	for i < len(data) {
		tag, n := binary.Uvarint(data[i:])
		if n <= 0 {
			return nil, fmt.Errorf("protobuf tag 解码失败（偏移 %d）", i)
		}
		i += n
		num, wire := int(tag>>3), byte(tag&0x7)
		switch wire {
		case 0:
			v, n2 := binary.Uvarint(data[i:])
			if n2 <= 0 {
				return nil, fmt.Errorf("protobuf varint 解码失败（字段 %d）", num)
			}
			i += n2
			fields = append(fields, qimeiPBField{Num: num, Wire: 0, Varint: v})
		case 2:
			l, n2 := binary.Uvarint(data[i:])
			if n2 <= 0 {
				return nil, fmt.Errorf("protobuf 长度解码失败（字段 %d）", num)
			}
			i += n2
			if l > uint64(len(data)-i) {
				return nil, fmt.Errorf("protobuf 字段 %d 长度越界", num)
			}
			fields = append(fields, qimeiPBField{Num: num, Wire: 2, Bytes: data[i : i+int(l)]})
			i += int(l)
		default:
			return nil, fmt.Errorf("protobuf 不支持的 wire 类型 %d（字段 %d）", wire, num)
		}
	}
	return fields, nil
}

func qimeiFieldByNum(fields []qimeiPBField, num int) (qimeiPBField, bool) {
	for _, f := range fields {
		if f.Num == num {
			return f, true
		}
	}
	return qimeiPBField{}, false
}

// ---------------------------------------------------------------------------
// 整机硬件模板与画像数据
// ---------------------------------------------------------------------------

type qimeiCPUModel struct {
	Brand   string
	Name    string
	Family  string
	Model   string
	Feature string
	Vendor  string
	Socket  string
	Cores   int
	Threads int
	// IGPU 标注该 CPU 是否自带核显以及对应型号（uhd770/radeon），空表示无核显。
	IGPU string
}

type qimeiDiskModel struct {
	Name     string
	Firmware string
	Bus      string
	Bytes    int64
}

type qimeiGPUModel struct {
	Name   string
	Vendor string
	PCI    string
}

type qimeiOSModel struct {
	Name  string
	Build string
	Win11 bool
}

var qimeiCPUsBySocket = map[string][]qimeiCPUModel{
	"LGA1700": {
		{"Intel64 Family 6 Model 151 Stepping 5, GenuineIntel", "12th Gen Intel(R) Core(TM) i5-12400F", "6", "9705", "BFEBFBFF00090675", "Intel", "LGA1700", 6, 12, ""},
		{"Intel64 Family 6 Model 183 Stepping 1, GenuineIntel", "13th Gen Intel(R) Core(TM) i5-13400", "6", "b701", "BFEBFBFF000B0671", "Intel", "LGA1700", 10, 16, ""},
		{"Intel64 Family 6 Model 183 Stepping 1, GenuineIntel", "13th Gen Intel(R) Core(TM) i7-13700K", "6", "b701", "BFEBFBFF000B0671", "Intel", "LGA1700", 16, 24, "uhd770"},
		{"Intel64 Family 6 Model 183 Stepping 1, GenuineIntel", "13th Gen Intel(R) Core(TM) i5-13600KF", "6", "b701", "BFEBFBFF000B0671", "Intel", "LGA1700", 14, 20, ""},
		{"Intel64 Family 6 Model 183 Stepping 1, GenuineIntel", "14th Gen Intel(R) Core(TM) i7-14700K", "6", "b701", "BFEBFBFF000B0671", "Intel", "LGA1700", 20, 28, "uhd770"},
		{"Intel64 Family 6 Model 183 Stepping 1, GenuineIntel", "14th Gen Intel(R) Core(TM) i5-14600KF", "6", "b701", "BFEBFBFF000B0671", "Intel", "LGA1700", 14, 20, ""},
		{"Intel64 Family 6 Model 151 Stepping 5, GenuineIntel", "12th Gen Intel(R) Core(TM) i3-12100F", "6", "9705", "BFEBFBFF00090675", "Intel", "LGA1700", 4, 8, ""},
	},
	"AM4": {
		{"AMD64 Family 25 Model 33 Stepping 2, AuthenticAMD", "AMD Ryzen 5 5600X 6-Core Processor", "25", "2102", "178BFBFF00A20F10", "AMD", "AM4", 6, 12, ""},
		{"AMD64 Family 25 Model 33 Stepping 2, AuthenticAMD", "AMD Ryzen 5 5600 6-Core Processor", "25", "2102", "178BFBFF00A20F10", "AMD", "AM4", 6, 12, ""},
		{"AMD64 Family 25 Model 80 Stepping 0, AuthenticAMD", "AMD Ryzen 7 5700X 8-Core Processor", "25", "5000", "178BFBFF00A20F10", "AMD", "AM4", 8, 16, ""},
		{"AMD64 Family 23 Model 113 Stepping 0, AuthenticAMD", "AMD Ryzen 5 3600 6-Core Processor", "23", "7100", "178BFBFF00870F10", "AMD", "AM4", 6, 12, ""},
	},
	"AM5": {
		{"AMD64 Family 25 Model 97 Stepping 2, AuthenticAMD", "AMD Ryzen 5 7600 6-Core Processor", "25", "6102", "178BFBFF00A60F12", "AMD", "AM5", 6, 12, "radeon"},
		{"AMD64 Family 25 Model 97 Stepping 2, AuthenticAMD", "AMD Ryzen 5 7500F 6-Core Processor", "25", "6102", "178BFBFF00A60F12", "AMD", "AM5", 6, 12, ""},
		{"AMD64 Family 25 Model 97 Stepping 2, AuthenticAMD", "AMD Ryzen 7 7700X 8-Core Processor", "25", "6102", "178BFBFF00A60F12", "AMD", "AM5", 8, 16, "radeon"},
		{"AMD64 Family 25 Model 97 Stepping 2, AuthenticAMD", "AMD Ryzen 7 7800X3D 8-Core Processor", "25", "6102", "178BFBFF00A60F12", "AMD", "AM5", 8, 16, "radeon"},
	},
	"LGA1200": {
		{"Intel64 Family 6 Model 167 Stepping 1, GenuineIntel", "11th Gen Intel(R) Core(TM) i5-11400F", "6", "a701", "BFEBFBFF000A0671", "Intel", "LGA1200", 6, 12, ""},
		{"Intel64 Family 6 Model 165 Stepping 5, GenuineIntel", "Intel(R) Core(TM) i5-10400F CPU @ 2.90GHz", "6", "a505", "BFEBFBFF000A0655", "Intel", "LGA1200", 6, 12, ""},
		{"Intel64 Family 6 Model 165 Stepping 3, GenuineIntel", "Intel(R) Core(TM) i7-10700K CPU @ 3.80GHz", "6", "a503", "BFEBFBFF000A0653", "Intel", "LGA1200", 8, 16, ""},
	},
	"LGA1151": {
		{"Intel64 Family 6 Model 158 Stepping 10, GenuineIntel", "Intel(R) Core(TM) i7-9700 CPU @ 3.00GHz", "6", "9e0a", "BFEBFBFF000906EA", "Intel", "LGA1151", 8, 8, ""},
		{"Intel64 Family 6 Model 158 Stepping 10, GenuineIntel", "Intel(R) Core(TM) i5-9400F CPU @ 2.90GHz", "6", "9e0a", "BFEBFBFF000906EA", "Intel", "LGA1151", 6, 6, ""},
	},
}

var qimeiDiskPool = []qimeiDiskModel{
	{"Samsung SSD 980 PRO 1TB", "5B2QGXA7", "NVMe", 1000204886016},
	{"Samsung SSD 970 EVO Plus 500GB", "2B2QEXM7", "NVMe", 500107862016},
	{"KIOXIA EXCERIA NVMe SSD 512GB", "AGHA4101", "NVMe", 512110190592},
	{"SK hynix BC711 NVMe 1TB", "H5018B10", "NVMe", 1024209543168},
	{"WDC WD10EZEX-08WN4A0", "01.01A01", "SATA", 1000204886016},
	{"Seagate ST1000DM010-2EP102", "CC43", "SATA", 1000204886016},
	{"Kingston SA400S37240G", "SBFK25D1", "SATA", 240057409536},
	{"SanDisk SDSSDA-1T00", "411100RL", "SATA", 1000204886016},
	{"Crucial MX500 500GB", "M3CR045", "SATA", 500107862016},
	{"WDC WD40EZAZ-00SF3B0", "80.00A80", "SATA", 4000787030016},
}

// 核显只与自带核显的 CPU 组合，且 PCI 子系统厂商按主板厂商派生。
var qimeiIntegratedGPUs = map[string]qimeiGPUModel{
	"uhd770": {"Intel(R) UHD Graphics 770", "Intel", `PCI\VEN_8086&DEV_A780&SUBSYS_88821043&REV_04`},
	"radeon": {"AMD Radeon(TM) Graphics", "AMD", `PCI\VEN_1002&DEV_164E&SUBSYS_D0001002&REV_C1`},
}

// 独立显卡与 CPU/平台无关，无核显的 CPU 必须从这里选择。
var qimeiDiscreteGPUPool = []qimeiGPUModel{
	{"NVIDIA GeForce RTX 4060", "NVIDIA", `PCI\VEN_10DE&DEV_2882&SUBSYS_40601849&REV_A1`},
	{"NVIDIA GeForce GTX 1660 SUPER", "NVIDIA", `PCI\VEN_10DE&DEV_21C4&SUBSYS_37071458&REV_A1`},
	{"NVIDIA GeForce RTX 3060", "NVIDIA", `PCI\VEN_10DE&DEV_2504&SUBSYS_39761462&REV_A1`},
	{"NVIDIA GeForce GTX 1650", "NVIDIA", `PCI\VEN_10DE&DEV_1F82&SUBSYS_1F8210DE&REV_A1`},
	{"AMD Radeon RX 6600", "AMD", `PCI\VEN_1002&DEV_73FF&SUBSYS_73FF1DA2&REV_C7`},
}

var qimeiOSPool = []qimeiOSModel{
	{"Windows 10 Pro", "10.0.19045", false},
	{"Windows 10 Home", "10.0.19045", false},
	{"Windows 10 Pro", "10.0.19044", false},
	{"Windows 11 Pro", "10.0.22631", true},
	{"Windows 11 Home", "10.0.22000", true},
	{"Windows 11 Pro", "10.0.26100", true},
	{"Windows 11 Home", "10.0.26100", true},
}

type qimeiBoardTemplate struct {
	Manufacturer string
	BoardVendor  string
	BoardProduct string
	Socket       string
	BIOSVendor   string
	BIOSVersion  string
	BIOSYear     int
	BIOSMonth    time.Month
	BIOSDay      int
	SubsysVendor string
}

var qimeiBoards = []qimeiBoardTemplate{
	{"ASUSTeK COMPUTER INC.", "ASUSTeK COMPUTER INC.", "PRIME B760M-A D4", "LGA1700", "American Megatrends Inc.", "1836", 2025, time.April, 16, "1043"},
	{"Micro-Star International Co., Ltd.", "Micro-Star International Co., Ltd.", "PRO B760M-P DDR4", "LGA1700", "American Megatrends Inc.", "1.30", 2025, time.August, 12, "1462"},
	{"Gigabyte Technology Co., Ltd.", "Gigabyte Technology Co., Ltd.", "Z790 AORUS ELITE AX", "LGA1700", "American Megatrends Inc.", "F12", 2025, time.June, 3, "1458"},
	{"ASUSTeK COMPUTER INC.", "ASUSTeK COMPUTER INC.", "PRIME H610M-K D4", "LGA1700", "American Megatrends Inc.", "2801", 2024, time.May, 21, "1043"},
	{"ASRock", "ASRock", "B660M Pro RS", "LGA1700", "American Megatrends Inc.", "12.03", 2024, time.September, 18, "1849"},
	{"Colorful", "Colorful", "BATTLE-AX B760M-PLUS", "LGA1700", "American Megatrends Inc.", "5.17", 2025, time.March, 6, "7377"},
	{"ASUSTeK COMPUTER INC.", "ASUSTeK COMPUTER INC.", "TUF GAMING B550-PLUS", "AM4", "American Megatrends Inc.", "3404", 2024, time.November, 12, "1043"},
	{"ASRock", "ASRock", "B550M Steel Legend", "AM4", "American Megatrends Inc.", "P3.40", 2024, time.August, 8, "1849"},
	{"Micro-Star International Co., Ltd.", "Micro-Star International Co., Ltd.", "B450M-A PRO MAX", "AM4", "American Megatrends Inc.", "7C52v3D", 2023, time.October, 19, "1462"},
	{"Gigabyte Technology Co., Ltd.", "Gigabyte Technology Co., Ltd.", "X570 AORUS ELITE", "AM4", "American Megatrends Inc.", "F38", 2024, time.March, 22, "1458"},
	{"Micro-Star International Co., Ltd.", "Micro-Star International Co., Ltd.", "MAG B650 TOMAHAWK WIFI", "AM5", "American Megatrends Inc.", "7D75v1C", 2025, time.June, 10, "1462"},
	{"Gigabyte Technology Co., Ltd.", "Gigabyte Technology Co., Ltd.", "B650M DS3H", "AM5", "American Megatrends Inc.", "F22", 2025, time.September, 5, "1458"},
	{"ASUSTeK COMPUTER INC.", "ASUSTeK COMPUTER INC.", "ROG STRIX B650E-F GAMING WIFI", "AM5", "American Megatrends Inc.", "2613", 2025, time.December, 2, "1043"},
	{"Micro-Star International Co., Ltd.", "Micro-Star International Co., Ltd.", "B560M PRO-VDH WIFI", "LGA1200", "American Megatrends Inc.", "7D18vA9", 2023, time.May, 16, "1462"},
	{"ASUSTeK COMPUTER INC.", "ASUSTeK COMPUTER INC.", "PRIME B365M-A", "LGA1151", "American Megatrends Inc.", "2208", 2022, time.November, 25, "1043"},
	{"Gigabyte Technology Co., Ltd.", "Gigabyte Technology Co., Ltd.", "B365M DS3H", "LGA1151", "American Megatrends Inc.", "F10", 2023, time.February, 14, "1458"},
}

type qimeiAdapterTemplate struct {
	Name string
	Type int
	OUIs []string
}

var qimeiAdapterPool = []qimeiAdapterTemplate{
	{"Intel(R) Ethernet Controller I226-V", 6, []string{"001B21", "3C970E", "7CD30A"}},
	{"Realtek PCIe GbE Family Controller", 6, []string{"00E04C", "4CEDFB", "1C6F65"}},
	{"Intel(R) Wi-Fi 6E AX211 160MHz", 71, []string{"7CD30A", "3C970E", "34C9F0"}},
	{"Realtek 8822CE Wireless LAN 802.11ac PCI-E NIC", 71, []string{"00E04C", "4C8FA7"}},
	{"Intel(R) Wi-Fi 6 AX201 160MHz", 71, []string{"7CD30A", "3C970E"}},
}

var qimeiResolutionPool = []string{"2560x1440", "1920x1080", "3840x2160", "2560x1080"}
var qimeiChromePool = []string{"131.0.6778.86", "138.0.7204.97", "144.0.7559.59"}
var qimeiEdgePool = []string{"131.0.2903.112", "138.0.3351.83"}

var qimeiSerialPlaceholders = []string{
	"System Serial Number", "To be filled by O.E.M.", "Default string", "None",
}

var qimeiLANPrefixes = []string{"192.168.0.", "192.168.1.", "192.168.31.", "192.168.50.", "10.0.0."}

// qimeiReferenceMonthStart 返回当前自然月（UTC+8）月初的 Unix 时间戳，作为
// 画像时间线的参照点。同一个月内生成结果确定，跨月自动前移，避免长时间
// 运行的实例签发的新设备一直停留在旧日期。
func qimeiReferenceMonthStart() int64 {
	now := time.Now().In(qimeiCST)
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, qimeiCST).Unix()
}

var qimeiCST = time.FixedZone("CST", 8*3600)

const qimeiHostnameChars = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

type qimeiDeviceProfile struct {
	GUID         string
	Hostname     string
	Manufacturer string
	Board        qimeiBoardTemplate
	CPU          qimeiCPUModel
	Disk         qimeiDiskModel
	GPU          qimeiGPUModel
	OS           qimeiOSModel
	MemoryGB     int
	FirstMAC     string
	Adapters     []string
	BIOSUnix     int64
	InstallUnix  int64
	LastBootUnix int64
	Events       []string
	KStamps      []string
	MachineGUID  string
	SystemUUID   string
	SMBIOSUUID   string
	VolumeGUID   string
	ProductID    string
	Serial       string
	Resolution   string
	ChromeVer    string
	EdgeVer      string
	LANIP        string
}

func qimeiGuidSeed(guid string) int64 {
	sum := sha256.Sum256([]byte("yyb:qimei-profile:" + strings.ToLower(guid)))
	return int64(binary.LittleEndian.Uint64(sum[:8]))
}

func qimeiRandHex(rng *rand.Rand, nBytes int) string {
	b := make([]byte, nBytes)
	for i := range b {
		b[i] = byte(rng.Intn(256))
	}
	return hex.EncodeToString(b)
}

func qimeiPick[T any](rng *rand.Rand, pool []T) T {
	return pool[rng.Intn(len(pool))]
}

func qimeiUUID(rng *rand.Rand, upper bool) string {
	var b [16]byte
	for i := range b {
		b[i] = byte(rng.Intn(256))
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	s := fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	if upper {
		return strings.ToUpper(s)
	}
	return s
}

func qimeiMAC(rng *rand.Rand, oui string) string {
	oui = strings.ToLower(oui)
	tail := make([]byte, 3)
	for i := range tail {
		tail[i] = byte(rng.Intn(256))
	}
	return oui + hex.EncodeToString(tail)
}

func qimeiFormatCST(sec int64) string {
	return time.Unix(sec, 0).In(qimeiCST).Format("2006-01-02 15:04:05")
}

// qimeiGPUPCIWithBoardSubsystem 将 PCI 子系统厂商 ID（SUBSYS_ 后 8 位中的后 4 位）
// 替换为当前主板厂商 ID，使核显子系统与主板厂商一致。
func qimeiGPUPCIWithBoardSubsystem(pci, subsysVendor string) string {
	subsysVendor = strings.ToUpper(strings.TrimSpace(subsysVendor))
	if len(subsysVendor) != 4 {
		return pci
	}
	const marker = "SUBSYS_"
	idx := strings.Index(pci, marker)
	if idx < 0 {
		return pci
	}
	start := idx + len(marker)
	if start+8 > len(pci) {
		return pci
	}
	return pci[:start+4] + subsysVendor + pci[start+8:]
}

// buildAppstoreQimeiProfileData 按 guid 确定性生成一套完整且自洽的 PC 设备画像。
// 注册 protobuf 与订阅 type=5 属性帧共用这份数据，避免出现两套硬件。
func buildAppstoreQimeiProfileData(guid string) qimeiDeviceProfile {
	guid = strings.ToLower(guid)
	rng := rand.New(rand.NewSource(qimeiGuidSeed(guid)))

	board := qimeiPick(rng, qimeiBoards)
	cpu := qimeiPick(rng, qimeiCPUsBySocket[board.Socket])
	disk := qimeiPick(rng, qimeiDiskPool)
	// GPU 与 CPU/平台绑定：无核显 CPU（F/KF 及 AMD 非 APU）只能配独立显卡；
	// 有核显的 CPU 在核显与独立显卡之间随机，核显的 PCI 子系统厂商跟随主板。
	var gpu qimeiGPUModel
	if cpu.IGPU != "" && rng.Intn(2) == 0 {
		gpu = qimeiIntegratedGPUs[cpu.IGPU]
		gpu.PCI = qimeiGPUPCIWithBoardSubsystem(gpu.PCI, board.SubsysVendor)
	} else {
		gpu = qimeiPick(rng, qimeiDiscreteGPUPool)
	}

	// 系统版本与平台年代匹配：老平台（LGA1151 / LGA1200）只配 Windows 10。
	osChoices := make([]qimeiOSModel, 0, len(qimeiOSPool))
	for _, os := range qimeiOSPool {
		if (board.Socket == "LGA1151" || board.Socket == "LGA1200") && os.Win11 {
			continue
		}
		osChoices = append(osChoices, os)
	}
	osModel := qimeiPick(rng, osChoices)

	memOptions := []int{8, 16, 16, 32}
	if cpu.Cores >= 8 {
		memOptions = []int{16, 32, 32, 64}
	}
	memoryGB := qimeiPick(rng, memOptions)

	hostname := "DESKTOP-"
	var hb [7]byte
	for i := range hb {
		hb[i] = qimeiHostnameChars[rng.Intn(len(qimeiHostnameChars))]
	}
	hostname += string(hb[:])

	// 网卡：首网卡固定为物理以太网，其余网卡名称不重复，MAC 使用对应厂商 OUI。
	firstAdapter := qimeiAdapterPool[rng.Intn(2)]
	firstMAC := qimeiMAC(rng, qimeiPick(rng, firstAdapter.OUIs))
	adapters := []string{fmt.Sprintf("%s,%d,%s", firstAdapter.Name, firstAdapter.Type, firstMAC)}
	usedNames := map[string]bool{firstAdapter.Name: true}
	nExtra := 1 + rng.Intn(2)
	if rng.Intn(2) == 0 {
		nExtra++
	}
	for i := 0; i < nExtra; i++ {
		idx := 2 + rng.Intn(len(qimeiAdapterPool)-2)
		a := qimeiAdapterPool[idx]
		if usedNames[a.Name] {
			continue
		}
		usedNames[a.Name] = true
		mac := qimeiMAC(rng, qimeiPick(rng, a.OUIs))
		adapters = append(adapters, fmt.Sprintf("%s,%d,%s", a.Name, a.Type, mac))
	}

	// 时间线：BIOS 发布日期 → 系统安装 → 事件日志/k 时间戳/最近启动，全部保持在
	// 参照时间（当前自然月月初）之前且先后顺序合理。
	refUnix := qimeiReferenceMonthStart()
	biosUnix := time.Date(board.BIOSYear, board.BIOSMonth, board.BIOSDay, 0, 0, 0, 0, time.UTC).Unix()
	installUnix := biosUnix + 24*3600 + int64(rng.Intn(240*24*3600))
	maxInstall := refUnix - 5*86400
	if installUnix > maxInstall {
		installUnix = maxInstall
	}
	if installUnix < biosUnix+24*3600 {
		installUnix = biosUnix + 24*3600
	}
	lastBootUnix := installUnix + 3600 + int64(rng.Intn(30*24*3600))
	if lastBootUnix > refUnix-3600 {
		lastBootUnix = refUnix - 3600
	}

	eventIDs := []int{43, 19, 7024, 7040, 6005, 6006, 1074}
	var events []string
	for i := 0; i < 4+rng.Intn(3); i++ {
		id := eventIDs[rng.Intn(len(eventIDs))]
		sec := installUnix + 3600 + int64(rng.Intn(150*24*3600))
		if sec > refUnix-3600 {
			sec = refUnix - 3600
		}
		events = append(events, fmt.Sprintf("%d,%s", id, qimeiFormatCST(sec)))
	}
	var ks []string
	for i := 1; i <= 6; i++ {
		sec := installUnix + int64(rng.Intn(120*24*3600))
		if sec > refUnix-3600 {
			sec = refUnix - 3600
		}
		ks = append(ks, fmt.Sprintf("k%d:%d", i, sec))
	}

	// UUID / 卷 GUID：系统 UUID 与 SMBIOS UUID 同源，卷 GUID 使用标准格式。
	sysUUID := qimeiUUID(rng, true)
	machineGUID := qimeiUUID(rng, false)
	volumeGUID := `\\?\Volume{` + strings.ToLower(qimeiUUID(rng, false)) + `}\`

	return qimeiDeviceProfile{
		GUID:         guid,
		Hostname:     hostname,
		Manufacturer: board.Manufacturer,
		Board:        board,
		CPU:          cpu,
		Disk:         disk,
		GPU:          gpu,
		OS:           osModel,
		MemoryGB:     memoryGB,
		FirstMAC:     firstMAC,
		Adapters:     adapters,
		BIOSUnix:     biosUnix,
		InstallUnix:  installUnix,
		LastBootUnix: lastBootUnix,
		Events:       events,
		KStamps:      ks,
		MachineGUID:  machineGUID,
		SystemUUID:   sysUUID,
		SMBIOSUUID:   sysUUID,
		VolumeGUID:   volumeGUID,
		ProductID: fmt.Sprintf("%05d-%05d-%05d-AA%03d",
			30000+rng.Intn(9999), rng.Intn(100000), rng.Intn(100000), rng.Intn(1000)),
		Serial:     qimeiPick(rng, qimeiSerialPlaceholders),
		Resolution: qimeiPick(rng, qimeiResolutionPool),
		ChromeVer:  qimeiPick(rng, qimeiChromePool),
		EdgeVer:    qimeiPick(rng, qimeiEdgePool),
		LANIP:      qimeiPick(rng, qimeiLANPrefixes) + fmt.Sprintf("%d", 2+rng.Intn(250)),
	}
}

// buildAppstoreQimeiProfile 生成 cpt=1 注册明文 protobuf。画像字段由 guid
// 确定性生成（时间戳字段除外），同一账号重签时画像字节稳定。
func buildAppstoreQimeiProfile(guid string) []byte {
	p := buildAppstoreQimeiProfileData(guid)
	// 使用独立 rng 生成头部随机后缀与浏览器遥测细节，保证与画像字段互不干扰。
	rng := rand.New(rand.NewSource(qimeiGuidSeed(p.GUID) ^ 0x5bd1e995))

	fifty := map[string]any{
		"edgeid": strings.ToUpper(qimeiRandHex(rng, 16)),
		"gpudn":  p.GPU.Name,
		"gpupci": p.GPU.PCI,
		"ov":     "5.1.4.3",
		"war":    p.Resolution,
		"wcv":    p.ChromeVer,
		"wdl":    []int{45056, 65536, 24576}[rng.Intn(3)],
		"wev":    p.EdgeVer,
		"wlr":    p.Resolution,
		"wlt":    1,
		"wmc":    1,
		"wnp":    []int{8, 16, 24}[rng.Intn(3)],
		"wot":    0,
		"wpr":    p.Resolution,
		"wul":    "zh-CN",
	}
	fiftyJSON, _ := json.Marshal(fifty)

	osDesc := fmt.Sprintf("Windows %s,level %s", p.OS.Name, p.OS.Build)
	biosDate := fmt.Sprintf("%02d/%02d/%04d", int(p.Board.BIOSMonth), p.Board.BIOSDay, p.Board.BIOSYear)

	var header []byte
	header = qimeiAppendFieldVarint(header, 1, 1)
	header = qimeiAppendFieldString(header, 2, fmt.Sprintf("%d%s", timeNowMillis(), qimeiRandHex(rng, 8)))
	header = qimeiAppendFieldVarint(header, 3, 3)
	header = qimeiAppendFieldString(header, 4, qimeiAppKey)
	header = qimeiAppendFieldString(header, 5, "5.1.4.3")
	header = qimeiAppendFieldString(header, 6, "5.10.8300.6980")
	header = qimeiAppendFieldString(header, 7, osDesc)
	header = qimeiAppendFieldString(header, 8, "To be filled by O.E.M.")
	header = qimeiAppendFieldString(header, 9, "")
	header = qimeiAppendFieldString(header, 10, p.GUID)
	header = qimeiAppendFieldString(header, 11, "AndrowsStore.exe")
	header = qimeiAppendFieldString(header, 12, "net_6")
	header = qimeiAppendFieldVarint(header, 13, 1)

	var pb []byte
	pb = qimeiAppendFieldString(pb, 1, p.Hostname)
	pb = qimeiAppendFieldString(pb, 2, `C:\Program Files\Tencent\Androws\Application\5.10.8300.6980\AndrowsStore.exe`)
	pb = qimeiAppendFieldString(pb, 3, "0")
	pb = qimeiAppendFieldString(pb, 4, p.Hostname)
	pb = qimeiAppendFieldString(pb, 5, p.Manufacturer)
	pb = qimeiAppendFieldString(pb, 6, "AMD64")
	pb = qimeiAppendFieldString(pb, 7, p.CPU.Brand)
	pb = qimeiAppendFieldString(pb, 8, p.CPU.Family)
	pb = qimeiAppendFieldString(pb, 9, p.CPU.Model)
	pb = qimeiAppendFieldString(pb, 10, qimeiFormatCST(p.InstallUnix))
	pb = qimeiAppendFieldString(pb, 11, p.Board.BoardVendor)
	pb = qimeiAppendFieldString(pb, 12, p.Board.BoardProduct)
	pb = qimeiAppendFieldString(pb, 13, p.Board.BIOSVendor)
	pb = qimeiAppendFieldString(pb, 14, p.Board.BIOSVersion)
	pb = qimeiAppendFieldString(pb, 15, biosDate)
	pb = qimeiAppendFieldString(pb, 16, "Chinese (Simplified) - US Keyboard;")
	pb = qimeiAppendFieldString(pb, 17, "中国标准时间")
	pb = qimeiAppendFieldString(pb, 18, fmt.Sprintf("%d", int64(p.MemoryGB)*1024*1024*1024))
	pb = qimeiAppendFieldString(pb, 19, "140737488224256")
	pb = qimeiAppendFieldString(pb, 20, p.FirstMAC)
	pb = qimeiAppendFieldString(pb, 21, p.VolumeGUID)
	pb = qimeiAppendFieldString(pb, 22, p.Disk.Name)
	pb = qimeiAppendFieldString(pb, 23, p.Disk.Firmware)
	pb = qimeiAppendFieldString(pb, 24, p.CPU.Name)
	pb = qimeiAppendFieldString(pb, 25, p.CPU.Feature)
	pb = qimeiAppendFieldString(pb, 26, p.ProductID)
	pb = qimeiAppendFieldString(pb, 27, p.MachineGUID)
	pb = qimeiAppendFieldString(pb, 28, p.SystemUUID)
	pb = qimeiAppendFieldString(pb, 29, p.Serial)
	pb = qimeiAppendFieldString(pb, 30, p.SMBIOSUUID)
	pb = qimeiAppendFieldString(pb, 32, strings.ToUpper(qimeiRandHex(rng, 16)))
	pb = qimeiAppendFieldString(pb, 33, qimeiUUID(rng, true))
	pb = qimeiAppendFieldString(pb, 34, qimeiUUID(rng, true))
	pb = qimeiAppendFieldString(pb, 35, qimeiFormatCST(p.LastBootUnix))
	pb = qimeiAppendFieldString(pb, 36, strings.Join(p.Events, ";")+";")
	pb = qimeiAppendFieldString(pb, 38, "0")
	pb = qimeiAppendFieldString(pb, 40, "0")
	pb = qimeiAppendFieldString(pb, 41, fmt.Sprintf("%d", p.Disk.Bytes))
	pb = qimeiAppendFieldString(pb, 42, strings.Join(p.Adapters, ";")+";")
	pb = qimeiAppendFieldString(pb, 43, p.Disk.Bus+" "+p.Disk.Name)
	pb = qimeiAppendFieldString(pb, 44, fmt.Sprintf("%d", int64(100000000000000000)+rng.Int63n(89999999999999999)))
	pb = qimeiAppendFieldString(pb, 45, strings.Join(p.KStamps, ";")+";")
	pb = qimeiAppendFieldString(pb, 48, p.LANIP)
	pb = qimeiAppendFieldVarint(pb, 49, 2)
	pb = qimeiAppendFieldString(pb, 50, string(fiftyJSON))
	pb = qimeiAppendFieldString(pb, 54, "{}")
	pb = qimeiAppendFieldString(pb, 55, "{}")

	var out []byte
	out = qimeiAppendFieldMessage(out, 1, header)
	out = qimeiAppendFieldMessage(out, 2, pb)
	return out
}

// ---------------------------------------------------------------------------
// 响应解析与签发编排
// ---------------------------------------------------------------------------

// appstoreMintedQimei 是一次成功签发的设备身份。
type appstoreMintedQimei struct {
	Qimei36 string
	GUID    string
	Token   string
}

// parseQimeiMintResponse 解析 snowflake cpt=1 响应明文 protobuf。
func parseQimeiMintResponse(plain []byte) (qimei36, guidEcho, token string, err error) {
	fields, perr := qimeiParseFields(plain)
	if perr != nil {
		return "", "", "", perr
	}
	if f, ok := qimeiFieldByNum(fields, 1); ok && f.Wire == 2 {
		qimei36 = string(f.Bytes)
	}
	if f, ok := qimeiFieldByNum(fields, 2); ok && f.Wire == 2 {
		guidEcho = string(f.Bytes)
	}
	if f, ok := qimeiFieldByNum(fields, 3); ok && f.Wire == 2 {
		token = string(f.Bytes)
	}
	if qimei36 == "" {
		return "", "", "", fmt.Errorf("snowflake 响应缺少 qimei36 字段")
	}
	return qimei36, guidEcho, token, nil
}

// mintPCQimei36Fn 是签发入口的包内 hook，测试可替换。
var mintPCQimei36Fn = MintPCQimei36

// MintPCQimei36 通过 snowflake cpt=1 为 guid 签发独立的真实 PC 型 qimei36。
// 带重试与退避；画像按 guid 确定性生成，重签稳定返回同一枚 qimei36。
func MintPCQimei36(ctx context.Context, guid string, client *http.Client) (*appstoreMintedQimei, error) {
	guid = strings.ToLower(strings.TrimSpace(guid))
	if len(guid) != 32 {
		return nil, fmt.Errorf("签发 qimei36 需要 32 位设备 guid，实为 %d 位", len(guid))
	}
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		minted, err := mintPCQimei36Once(ctx, guid, client)
		if err == nil {
			return minted, nil
		}
		lastErr = err
		select {
		case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("签发应用宝设备 qimei36 失败: %w", lastErr)
}

// verifyMintedGuidEcho 校验 snowflake 返回的 guid 回显与请求一致（空回显兼容旧网关）。
func verifyMintedGuidEcho(guid, echoed string) error {
	echoed = strings.TrimSpace(echoed)
	if echoed == "" {
		return nil
	}
	if !strings.EqualFold(echoed, guid) {
		return fmt.Errorf("snowflake 返回 guid 不匹配: got %q want %s", shortGUID(echoed), shortGUID(guid))
	}
	return nil
}

func mintPCQimei36Once(ctx context.Context, guid string, client *http.Client) (*appstoreMintedQimei, error) {
	req, err := buildQimeiCpt1(buildAppstoreQimeiProfile(guid))
	if err != nil {
		return nil, err
	}
	resp, plain, err := doQimeiCpt1(ctx, req, client)
	if err != nil {
		return nil, err
	}
	if resp.Code != 0 {
		return nil, fmt.Errorf("snowflake 返回 code=%d", resp.Code)
	}
	q36, echoedGUID, token, err := parseQimeiMintResponse(plain)
	if err != nil {
		return nil, err
	}
	if err := verifyMintedGuidEcho(guid, echoedGUID); err != nil {
		return nil, err
	}
	q36 = strings.ToLower(q36)
	if IsLegacySharedAppstoreQimei36(q36) {
		return nil, fmt.Errorf("snowflake 返回已风控的旧共享 qimei36: %s", q36)
	}
	if !IsPCAppstoreQimei36(q36) {
		return nil, fmt.Errorf("snowflake 返回非 PC 型 qimei36: %s", q36)
	}
	return &appstoreMintedQimei{Qimei36: q36, GUID: guid, Token: token}, nil
}

// qimeiProxyHTTPClient 按账号代理配置构造签发请求使用的 HTTP 客户端。
// 支持 http/http-connect 与 socks5/socks5h；无代理时返回 nil（走默认传输）。
// 配置了代理但格式非法时返回错误，绝不静默回退直连，避免从服务器出口暴露。
func qimeiProxyHTTPClient(proxyValue string, timeout time.Duration) (*http.Client, error) {
	proxyValue = strings.TrimSpace(proxyValue)
	if proxyValue == "" {
		return nil, nil
	}
	normalized, err := normalizeEnvSubscribeProxy(proxyValue)
	if err != nil {
		return nil, fmt.Errorf("签发请求代理配置无效: %w", err)
	}
	normalized = strings.Replace(normalized, "http-connect://", "http://", 1)
	normalized = strings.Replace(normalized, "socks5h://", "socks5://", 1)
	proxyURL, err := url.Parse(normalized)
	if err != nil {
		return nil, fmt.Errorf("签发请求代理地址无效: %w", err)
	}
	if timeout <= 0 {
		timeout = appstoreRegisterTimeout
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 http.ProxyURL(proxyURL),
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   timeout,
			ResponseHeaderTimeout: timeout,
		},
	}, nil
}
