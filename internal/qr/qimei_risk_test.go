package qr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func riskGUID(i int) string {
	return fmt.Sprintf("%032x", uint64(i)*0x9E3779B97F4A7C15+0x123456789ABCDEF0)
}

var (
	riskMACRE    = regexp.MustCompile(`^[0-9a-f]{12}$`)
	riskVolumeRE = regexp.MustCompile(`^\\\\\?\\Volume\{[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\}\\$`)
	riskHostRE   = regexp.MustCompile(`^DESKTOP-[A-Z2-9]{7}$`)
)

func riskOUIMap() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, a := range qimeiAdapterPool {
		m := map[string]bool{}
		for _, oui := range a.OUIs {
			m[strings.ToLower(oui)] = true
		}
		out[a.Name] = m
	}
	return out
}

func TestAppstoreProfileSelfConsistency(t *testing.T) {
	ouis := riskOUIMap()
	for i := 0; i < 120; i++ {
		guid := riskGUID(i)
		p := buildAppstoreQimeiProfileData(guid)
		if p.GUID != guid {
			t.Fatalf("profile guid = %q, want %q", p.GUID, guid)
		}
		if p.CPU.Socket != p.Board.Socket {
			t.Fatalf("guid %s CPU socket %s != board socket %s", guid, p.CPU.Socket, p.Board.Socket)
		}
		if p.Manufacturer == "" || p.Manufacturer != p.Board.BoardVendor {
			t.Fatalf("guid %s manufacturer %q != board vendor %q", guid, p.Manufacturer, p.Board.BoardVendor)
		}
		if !riskHostRE.MatchString(p.Hostname) {
			t.Fatalf("guid %s hostname %q malformed", guid, p.Hostname)
		}
		if p.Disk.Bytes <= 0 || (p.Disk.Bus != "NVMe" && p.Disk.Bus != "SATA") {
			t.Fatalf("guid %s disk bus/bytes invalid: %+v", guid, p.Disk)
		}
		if p.Disk.Bus == "SATA" && strings.Contains(strings.ToUpper(p.Disk.Name), "NVME") {
			t.Fatalf("guid %s SATA disk mislabeled as NVMe: %+v", guid, p.Disk)
		}
		if p.Disk.Bus == "NVMe" && !strings.Contains(strings.ToUpper(p.Disk.Name), "NVME") &&
			!strings.Contains(p.Disk.Name, "980 PRO") && !strings.Contains(p.Disk.Name, "970 EVO") {
			t.Fatalf("guid %s label mismatch for NVMe model: %+v", guid, p.Disk)
		}
		if p.MemoryGB < 8 || p.MemoryGB > 64 {
			t.Fatalf("guid %s memory = %d", guid, p.MemoryGB)
		}
		if p.SystemUUID == "" || p.SystemUUID != p.SMBIOSUUID || p.SystemUUID == p.MachineGUID {
			t.Fatalf("guid %s UUID consistency broken: sys=%q smbios=%q machine=%q", guid, p.SystemUUID, p.SMBIOSUUID, p.MachineGUID)
		}
		if !riskVolumeRE.MatchString(p.VolumeGUID) {
			t.Fatalf("guid %s volume GUID %q is not a valid Windows volume path", guid, p.VolumeGUID)
		}
		if (p.Board.Socket == "LGA1151" || p.Board.Socket == "LGA1200") && p.OS.Win11 {
			t.Fatalf("guid %s old socket %s paired with Windows 11 %+v", guid, p.Board.Socket, p.OS)
		}
		if !strings.HasPrefix(p.OS.Build, "10.0.") {
			t.Fatalf("guid %s OS build %q", guid, p.OS.Build)
		}
		if p.BIOSUnix >= p.InstallUnix || p.InstallUnix > p.LastBootUnix || p.LastBootUnix > qimeiReferenceMonthStart() {
			t.Fatalf("guid %s timeline broken: bios=%d install=%d boot=%d ref=%d", guid, p.BIOSUnix, p.InstallUnix, p.LastBootUnix, qimeiReferenceMonthStart())
		}
		if !riskMACRE.MatchString(p.FirstMAC) {
			t.Fatalf("guid %s first MAC %q malformed", guid, p.FirstMAC)
		}
		firstByte, _ := strconv.ParseUint(p.FirstMAC[:2], 16, 8)
		if firstByte&1 != 0 {
			t.Fatalf("guid %s first MAC %q is multicast", guid, p.FirstMAC)
		}
		if len(p.Adapters) < 2 {
			t.Fatalf("guid %s adapters = %v", guid, p.Adapters)
		}
		seenNames := map[string]bool{}
		seenMAC := map[string]bool{}
		for idx, raw := range p.Adapters {
			parts := strings.Split(raw, ",")
			if len(parts) != 3 {
				t.Fatalf("guid %s adapter %q malformed", guid, raw)
			}
			name, mac := parts[0], parts[2]
			if seenNames[name] {
				t.Fatalf("guid %s duplicate adapter name %q", guid, name)
			}
			seenNames[name] = true
			if seenMAC[mac] || !riskMACRE.MatchString(mac) {
				t.Fatalf("guid %s invalid/duplicate MAC %q", guid, mac)
			}
			seenMAC[mac] = true
			if !ouis[name][mac[:6]] {
				t.Fatalf("guid %s adapter %q MAC %q has non-vendor OUI", guid, name, mac)
			}
			if idx == 0 && mac != p.FirstMAC {
				t.Fatalf("guid %s first adapter MAC %q != firstMAC %q", guid, mac, p.FirstMAC)
			}
		}
		if len(p.Events) < 4 || len(p.Events) > 6 || len(p.KStamps) != 6 {
			t.Fatalf("guid %s event/k stamp counts invalid: %d/%d", guid, len(p.Events), len(p.KStamps))
		}
		for _, ev := range p.Events {
			parts := strings.SplitN(ev, ",", 2)
			if len(parts) != 2 {
				t.Fatalf("guid %s event %q malformed", guid, ev)
			}
			sec, err := time.ParseInLocation("2006-01-02 15:04:05", parts[1], qimeiCST)
			if err != nil {
				t.Fatalf("guid %s event time %q: %v", guid, parts[1], err)
			}
			if sec.Unix() < p.InstallUnix || sec.Unix() > qimeiReferenceMonthStart() {
				t.Fatalf("guid %s event %q outside [install=%d, ref=%d]", guid, ev, p.InstallUnix, qimeiReferenceMonthStart())
			}
		}
		for _, ks := range p.KStamps {
			parts := strings.SplitN(ks, ":", 2)
			if len(parts) != 2 {
				t.Fatalf("guid %s k stamp %q malformed", guid, ks)
			}
			sec, err := strconv.ParseInt(parts[1], 10, 64)
			if err != nil || sec < p.InstallUnix || sec > qimeiReferenceMonthStart() {
				t.Fatalf("guid %s k stamp %q outside [install=%d, ref=%d]", guid, ks, p.InstallUnix, qimeiReferenceMonthStart())
			}
		}
	}
}

func TestAppstoreProfileSerializedFieldsMatchData(t *testing.T) {
	for _, idx := range []int{0, 1, 7, 31, 99} {
		guid := riskGUID(idx)
		p := buildAppstoreQimeiProfileData(guid)
		top, err := qimeiParseFields(buildAppstoreQimeiProfile(guid))
		if err != nil {
			t.Fatal(err)
		}
		headerMsg, _ := qimeiFieldByNum(top, 1)
		profileMsg, _ := qimeiFieldByNum(top, 2)
		header, err := qimeiParseFields(headerMsg.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		body, err := qimeiParseFields(profileMsg.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		get := func(fields []qimeiPBField, num int) string {
			f, _ := qimeiFieldByNum(fields, num)
			return string(f.Bytes)
		}
		wantHeader7 := fmt.Sprintf("Windows %s,level %s", p.OS.Name, p.OS.Build)
		if get(header, 7) != wantHeader7 || get(header, 10) != guid {
			t.Fatalf("header mismatch: os=%q guid=%q", get(header, 7), get(header, 10))
		}
		checks := map[int]string{
			1:  p.Hostname,
			4:  p.Hostname,
			5:  p.Manufacturer,
			7:  p.CPU.Brand,
			8:  p.CPU.Family,
			9:  p.CPU.Model,
			10: qimeiFormatCST(p.InstallUnix),
			11: p.Board.BoardVendor,
			12: p.Board.BoardProduct,
			13: p.Board.BIOSVendor,
			14: p.Board.BIOSVersion,
			15: fmt.Sprintf("%02d/%02d/%04d", int(p.Board.BIOSMonth), p.Board.BIOSDay, p.Board.BIOSYear),
			18: strconv.FormatInt(int64(p.MemoryGB)*1024*1024*1024, 10),
			20: p.FirstMAC,
			21: p.VolumeGUID,
			22: p.Disk.Name,
			23: p.Disk.Firmware,
			24: p.CPU.Name,
			25: p.CPU.Feature,
			26: p.ProductID,
			27: p.MachineGUID,
			28: p.SystemUUID,
			29: p.Serial,
			30: p.SMBIOSUUID,
			35: qimeiFormatCST(p.LastBootUnix),
			41: strconv.FormatInt(p.Disk.Bytes, 10),
			42: strings.Join(p.Adapters, ";") + ";",
			43: p.Disk.Bus + " " + p.Disk.Name,
			48: p.LANIP,
		}
		for num, want := range checks {
			if got := get(body, num); got != want {
				t.Fatalf("guid %s field %d = %q, want %q", guid, num, got, want)
			}
		}
	}
}

func TestAppstoreAttributeMatchesProfileHardware(t *testing.T) {
	guid := riskGUID(7)
	qimei := "ae9e00e2112233445566778830001da1ac13"
	p := buildAppstoreQimeiProfileData(guid)
	var payload struct {
		Attr struct {
			EnvInfo map[string]any `json:"env_info"`
		} `json:"attr"`
		GUID string `json:"guid"`
		Type int    `json:"type"`
	}
	if err := json.Unmarshal([]byte(appstoreAttributePayload(guid, qimei, time.Now())), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Type != 5 || payload.GUID != guid {
		t.Fatalf("payload type/guid = %d/%q", payload.Type, payload.GUID)
	}
	env := payload.Attr.EnvInfo
	strChecks := map[string]string{
		"guid":            guid,
		"qimei":           qimei,
		"cpu_model":       p.CPU.Name,
		"cpu_vendor":      p.CPU.Vendor,
		"graphics_model":  p.GPU.Name,
		"graphics_vendor": p.GPU.Vendor,
		"system_version":  p.OS.Build,
	}
	for k, want := range strChecks {
		if got, _ := env[k].(string); got != want {
			t.Fatalf("env_info.%s = %q, want %q", k, got, want)
		}
	}
	numChecks := map[string]float64{
		"cpu_core_number":          float64(p.CPU.Threads),
		"physical_cpu_core_number": float64(p.CPU.Cores),
		"physical_memory":          float64(p.MemoryGB),
		"max_disk_size":            float64(p.Disk.Bytes),
		"yyb_install_time":         float64(p.InstallUnix),
	}
	for k, want := range numChecks {
		if got, _ := env[k].(float64); got != want {
			t.Fatalf("env_info.%s = %v, want %v", k, got, want)
		}
	}

	// 多账号画像不再千篇一律：应看到多组 CPU/硬件组合。
	cpus := map[string]bool{}
	combos := map[string]bool{}
	for i := 0; i < 40; i++ {
		pp := buildAppstoreQimeiProfileData(riskGUID(i))
		cpus[pp.CPU.Name] = true
		combos[fmt.Sprintf("%s|%s|%d", pp.CPU.Name, pp.Board.BoardProduct, pp.MemoryGB)] = true
	}
	if len(cpus) < 4 || len(combos) < 8 {
		t.Fatalf("too little hardware diversity: cpus=%d combos=%d", len(cpus), len(combos))
	}
}

func TestAppstoreHostnameUniquenessAndVariety(t *testing.T) {
	hosts := map[string]bool{}
	boards := map[string]bool{}
	for i := 0; i < 300; i++ {
		p := buildAppstoreQimeiProfileData(riskGUID(i))
		hosts[p.Hostname] = true
		boards[p.Board.BoardProduct] = true
	}
	if len(hosts) != 300 {
		t.Fatalf("hostname collisions: got %d unique out of 300", len(hosts))
	}
	if len(boards) < 8 {
		t.Fatalf("board variety too low: %d", len(boards))
	}
}

func TestVerifyMintedGuidEcho(t *testing.T) {
	const guid = "3fe3a92a0f5c32debd8dc2f8df1c2192"
	if err := verifyMintedGuidEcho(guid, ""); err != nil {
		t.Fatalf("empty echo should be tolerated: %v", err)
	}
	if err := verifyMintedGuidEcho(guid, strings.ToUpper(guid)); err != nil {
		t.Fatalf("case-insensitive echo rejected: %v", err)
	}
	if err := verifyMintedGuidEcho(guid, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err == nil {
		t.Fatal("mismatched guid echo must be rejected")
	}
}

func TestQimeiProxyClientRejectsInvalidProxyAndNeverFallsBackDirect(t *testing.T) {
	client, err := qimeiProxyHTTPClient("", 0)
	if err != nil || client != nil {
		t.Fatalf("empty proxy should use default transport, got client=%v err=%v", client, err)
	}
	client, err = qimeiProxyHTTPClient("127.0.0.1:7890", time.Second)
	if err != nil || client == nil {
		t.Fatalf("valid proxy rejected: client=%v err=%v", client, err)
	}
	if tr, ok := client.Transport.(*http.Transport); !ok || tr.Proxy == nil {
		t.Fatal("proxy transport not configured")
	}
	if _, err := qimeiProxyHTTPClient("https://proxy.local:8443", time.Second); err == nil {
		t.Fatal("invalid proxy scheme must fail instead of falling back to direct")
	}

	clearAppstoreProfileEnv(t)
	orig := mintPCQimei36Fn
	called := false
	mintPCQimei36Fn = func(context.Context, string, *http.Client) (*appstoreMintedQimei, error) {
		called = true
		return nil, fmt.Errorf("should not be reached")
	}
	t.Cleanup(func() { mintPCQimei36Fn = orig })
	_, err = mintAppstoreDeviceAttempt(context.Background(), "", appstoreDialOptions{
		ProxyValue: "https://proxy.local:8443",
		Timeout:    time.Second,
	})
	if err == nil || called {
		t.Fatalf("invalid proxy must fail before minting (err=%v called=%v)", err, called)
	}
}

func TestAppstoreProfileGPUMatchesPlatform(t *testing.T) {
	intelIGPU, amdIGPU := 0, 0
	for i := 1; i <= 600; i++ {
		guid := riskGUID(i)
		p := buildAppstoreQimeiProfileData(guid)
		switch p.GPU.Name {
		case "Intel(R) UHD Graphics 770":
			intelIGPU++
			if p.CPU.IGPU != "uhd770" || p.Board.Socket != "LGA1700" {
				t.Fatalf("guid %s: UHD 770 on unsupported platform: gpu=%s cpu=%s socket=%s", guid, p.GPU.Name, p.CPU.Name, p.Board.Socket)
			}
			if !strings.Contains(p.GPU.PCI, "DEV_A780") {
				t.Fatalf("guid %s: UHD 770 PCI = %q", guid, p.GPU.PCI)
			}
		case "AMD Radeon(TM) Graphics":
			amdIGPU++
			if p.CPU.IGPU != "radeon" || p.Board.Socket != "AM5" {
				t.Fatalf("guid %s: Radeon iGPU on unsupported platform: cpu=%s socket=%s", guid, p.CPU.Name, p.Board.Socket)
			}
			if !strings.Contains(p.GPU.PCI, "DEV_164E") {
				t.Fatalf("guid %s: Raphael iGPU PCI = %q", guid, p.GPU.PCI)
			}
		default:
			found := false
			for _, g := range qimeiDiscreteGPUPool {
				if g.Name == p.GPU.Name {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("guid %s: unknown GPU %q", guid, p.GPU.Name)
			}
			continue
		}
		// 核显 PCI 子系统厂商应跟随主板厂商（SUBSYS_<dev><vendor> 后 4 位）。
		idx := strings.Index(p.GPU.PCI, "SUBSYS_")
		if idx < 0 || idx+len("SUBSYS_")+8 > len(p.GPU.PCI) {
			t.Fatalf("guid %s: malformed integrated GPU PCI %q", guid, p.GPU.PCI)
		}
		gotVendor := p.GPU.PCI[idx+len("SUBSYS_")+4 : idx+len("SUBSYS_")+8]
		if !strings.EqualFold(gotVendor, p.Board.SubsysVendor) {
			t.Fatalf("guid %s: integrated GPU subsystem vendor %q != board vendor %q", guid, gotVendor, p.Board.SubsysVendor)
		}
	}
	if intelIGPU == 0 || amdIGPU == 0 {
		t.Fatalf("expected both Intel and AMD integrated GPU samples, got intel=%d amd=%d", intelIGPU, amdIGPU)
	}
}

func TestAppstoreCPUTableCPUIDConsistency(t *testing.T) {
	wants := map[string]struct{ model, feature string }{
		"13th Gen Intel(R) Core(TM) i5-13400":   {"b701", "BFEBFBFF000B0671"},
		"14th Gen Intel(R) Core(TM) i5-14600KF": {"b701", "BFEBFBFF000B0671"},
		"13th Gen Intel(R) Core(TM) i5-13600KF": {"b701", "BFEBFBFF000B0671"},
	}
	seen := map[string]bool{}
	for socket, cpus := range qimeiCPUsBySocket {
		for _, c := range cpus {
			if c.Model == "c602" || c.Model == "ba03" {
				t.Fatalf("socket %s CPU %s still uses wrong CPUID model %s", socket, c.Name, c.Model)
			}
			if want, ok := wants[c.Name]; ok {
				seen[c.Name] = true
				if c.Model != want.model || c.Feature != want.feature || c.Family != "6" {
					t.Fatalf("CPU %s = family=%s model=%s feature=%s, want %+v", c.Name, c.Family, c.Model, c.Feature, want)
				}
				if !strings.Contains(c.Brand, "Model 183 Stepping 1") {
					t.Fatalf("CPU %s brand %q does not match model 183 stepping 1", c.Name, c.Brand)
				}
			}
		}
	}
	for name := range wants {
		if !seen[name] {
			t.Fatalf("CPU %s missing from table", name)
		}
	}
}

func TestNewAppstoreGUIDHasNoUUIDv4Fingerprint(t *testing.T) {
	seen := map[string]bool{}
	nonV4 := 0
	for i := 0; i < 64; i++ {
		guid, err := newAppstoreGUID()
		if err != nil {
			t.Fatal(err)
		}
		if !hex32RE.MatchString(guid) || seen[guid] {
			t.Fatalf("invalid or duplicate guid %q", guid)
		}
		seen[guid] = true
		if guid[12] != '4' || strings.IndexByte("89ab", guid[16]) < 0 {
			nonV4++
		}
	}
	if nonV4 == 0 {
		t.Fatal("all generated guids have UUIDv4 version/variant bits; real device guids are plain random hex")
	}
}

func TestAppstoreClientIDStableUUIDv4(t *testing.T) {
	a := appstoreClientID(riskGUID(1))
	b := appstoreClientID(riskGUID(1))
	c := appstoreClientID(riskGUID(2))
	if a != b || a == c || !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(a) {
		t.Fatalf("client ids a=%q b=%q c=%q", a, b, c)
	}
}

func TestAppstoreBrowserPoolsNotFutureVersions(t *testing.T) {
	for _, v := range append(append([]string{}, qimeiChromePool...), qimeiEdgePool...) {
		parts := strings.Split(v, ".")
		if len(parts) != 4 {
			t.Fatalf("malformed browser version %q", v)
		}
		var major int
		if _, err := fmt.Sscanf(parts[0], "%d", &major); err != nil {
			t.Fatalf("malformed browser version %q: %v", v, err)
		}
		if major > 144 {
			t.Fatalf("browser version %q is newer than the captured CEF Chrome/144 era", v)
		}
	}
}
