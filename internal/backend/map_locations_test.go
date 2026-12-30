package backend

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"mihomo-tui/internal/domain"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func mapGeoWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMapPublicIPOnlyRealPublicEndpoints(t *testing.T) {
	for _, input := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "[2001:4860:4860::8888]", "::ffff:8.8.8.8"} {
		if _, ok := mapPublicIP(input); !ok {
			t.Errorf("public endpoint rejected: %s", input)
		}
	}
	for _, input := range []string{"127.0.0.1", "0.0.0.0", "::", "::1", "192.168.50.5", "10.0.0.1", "172.16.0.1", "169.254.1.2", "224.0.0.1", "255.255.255.255", "100.64.0.1", "198.18.0.1", "192.0.2.8", "198.51.100.1", "203.0.113.1", "2001:db8::1", "fc00::1", "fe80::1", "fe80::1%eth0", "ff02::1", "::ffff:127.0.0.1", "PRIVATE-SERVER.invalid", "https://PRIVATE-SERVER.invalid/SECRET", "8.8.8.8:443"} {
		if _, ok := mapPublicIP(input); ok {
			t.Errorf("nonpublic endpoint accepted: %s", input)
		}
	}
}

func TestMapConfiguredPrivateEndpointsAndRelativeProviderPaths(t *testing.T) {
	root := t.TempDir()
	provider := filepath.Join(root, "nodes.yaml")
	config := filepath.Join(root, "config.yaml")
	mapGeoWrite(t, provider, "proxies:\n  - name: Alpha\n    server: 8.8.8.8\n    password: PRIVATE-PASSWORD\n  - name: Beta\n    server: PRIVATE-DOMAIN.invalid\n    uuid: PRIVATE-UUID\n")
	mapGeoWrite(t, config, "proxies:\n  - name: Alpha\n    server: 8.8.8.8\nproxy-providers:\n  local:\n    path: nodes.yaml\n  same:\n    path: nodes.yaml\n")
	endpoints := mapReadEndpoints(config, root)
	if len(endpoints) != 2 || endpoints["Alpha"].ambiguous || endpoints["Alpha"].server != "8.8.8.8" || endpoints["Beta"].server != "private-domain.invalid" {
		t.Fatal("configured endpoint projection lost nodes or introduced ambiguity")
	}
	if path := mapProviderPath(root, "../outside.yaml"); path != "" {
		t.Fatal("relative provider escaped its declared working directory")
	}
	if path := mapProviderPath(root, provider); path != provider {
		t.Fatal("configured absolute provider path changed")
	}
	if path := mapProviderPath("", "nodes.yaml"); path != "" {
		t.Fatal("relative provider silently resolved from current process directory")
	}
}

func TestMapConflictingNamesRemainUnlocated(t *testing.T) {
	root := t.TempDir()
	provider := filepath.Join(root, "nodes.yaml")
	config := filepath.Join(root, "config.yaml")
	mapGeoWrite(t, provider, "proxies:\n  - name: Alpha\n    server: 1.1.1.1\n")
	mapGeoWrite(t, config, "proxies:\n  - name: Alpha\n    server: 8.8.8.8\nproxy-providers:\n  local:\n    path: nodes.yaml\n")
	if endpoint := mapReadEndpoints(config, root)["Alpha"]; !endpoint.ambiguous {
		t.Fatal("two distinct endpoint servers silently chosen as one node")
	}
	b := &Backend{opts: Options{ConfigFile: config, GeoProviderRoot: root}}
	nodes := []domain.Object{{"name": "Alpha"}}
	b.mapLocations(nodes)
	if location := domain.Obj(nodes[0]["location"]); location["status"] != "unlocated" || location["precision"] != "endpoint-ambiguous" {
		t.Fatal("conflicting node name acquired a geographic location")
	}
}

func TestMapHostsIsPassiveAndRejectsAmbiguousAddresses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts")
	mapGeoWrite(t, path, "127.0.0.1 localhost\n8.8.8.8 PRIVATE-DOMAIN.invalid alias.invalid # retained cache\n1.1.1.1 duplicate.invalid\n8.8.8.8 duplicate.invalid\n2001:4860:4860::8888 ipv6.invalid\n192.168.50.5 local.invalid\n")
	hosts := mapCachedHosts(path)
	if hosts["private-domain.invalid"] != netip.MustParseAddr("8.8.8.8") || hosts["alias.invalid"] != netip.MustParseAddr("8.8.8.8") || hosts["ipv6.invalid"] != netip.MustParseAddr("2001:4860:4860::8888") {
		t.Fatal("existing public hosts entries were not available")
	}
	for _, name := range []string{"localhost", "duplicate.invalid", "local.invalid", "uncached.invalid"} {
		if _, found := hosts[name]; found {
			t.Errorf("hosts entry should remain unlocated: %s", name)
		}
	}
}

type mapFakeGeoDB struct {
	record domain.Object
	err    error
	seen   net.IP
}

func (db *mapFakeGeoDB) Lookup(ip net.IP, value any) error {
	db.seen = append(net.IP(nil), ip...)
	*value.(*domain.Object) = db.record
	return db.err
}

func TestMapGeolocationUsesOnlyValidatedCoordinatesAndWhitelistedFields(t *testing.T) {
	geo := &mapFakeGeoDB{record: domain.Object{
		"country":  domain.Object{"iso_code": "GB", "names": domain.Object{"en": "United Kingdom", "zh-CN": "英国"}},
		"city":     domain.Object{"names": domain.Object{"en": "London"}},
		"location": domain.Object{"latitude": 51.5, "longitude": -0.1},
		"server":   "PRIVATE-IP", "password": "PRIVATE-PASSWORD", "uuid": "PRIVATE-UUID",
	}}
	location := mapIPLocation(geo, netip.MustParseAddr("8.8.8.8"))
	want := domain.Object{"latitude": 51.5, "longitude": -0.1, "country_code": "GB", "country": "英国", "city": "London", "source": "ip-offline", "status": "located", "precision": "city-estimate"}
	if !reflect.DeepEqual(location, want) || !geo.seen.Equal(net.ParseIP("8.8.8.8")) {
		t.Fatal("geographic summary did not match a validated database projection")
	}
	raw, _ := json.Marshal(location)
	if strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), "8.8.8.8") {
		t.Fatal("geographic summary exposed private endpoint or credentials")
	}
}

func TestMapCountryOnlyAndInvalidCoordinatesNeverInventPosition(t *testing.T) {
	for name, coordinates := range map[string]domain.Object{
		"missing": {}, "missing longitude": {"latitude": 1.0}, "outside latitude": {"latitude": 91.0, "longitude": 1.0},
		"outside longitude": {"latitude": 1.0, "longitude": -181.0}, "NaN": {"latitude": math.NaN(), "longitude": 1.0},
		"infinity": {"latitude": 1.0, "longitude": math.Inf(1)}, "string number": {"latitude": "1", "longitude": "2"},
	} {
		t.Run(name, func(t *testing.T) {
			db := &mapFakeGeoDB{record: domain.Object{"country": domain.Object{"iso_code": "SG"}, "location": coordinates}}
			location := mapIPLocation(db, netip.MustParseAddr("1.1.1.1"))
			if location["status"] != "unlocated" || location["precision"] != "country-only" || location["country_code"] != "SG" {
				t.Fatal("invalid coordinate record was not retained as country-only")
			}
			if _, exists := location["latitude"]; exists {
				t.Fatal("missing coordinates acquired a made-up latitude")
			}
		})
	}
	zero := mapIPLocation(&mapFakeGeoDB{record: domain.Object{"location": domain.Object{"latitude": 0.0, "longitude": 0.0}}}, netip.MustParseAddr("1.1.1.1"))
	if zero["status"] != "located" {
		t.Fatal("valid explicit equatorial coordinates treated as a missing record")
	}
}

func TestMapUnmatchedAndFailedOfflineLookupHaveNoDetails(t *testing.T) {
	for _, db := range []mapGeoLookup{nil, &mapFakeGeoDB{}, &mapFakeGeoDB{err: errors.New("PRIVATE-ENDPOINT-PASSWORD")}} {
		location := mapIPLocation(db, netip.MustParseAddr("8.8.8.8"))
		if location["status"] != "unlocated" || len(location) != 3 {
			t.Fatal("unavailable database introduced location details")
		}
	}
}

func TestMapLocationUnavailableSourcesDoNotProbeOrLeakEndpoints(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	hosts := filepath.Join(root, "hosts")
	mapGeoWrite(t, config, "proxies:\n  - name: Literal\n    server: 8.8.8.8\n    password: PRIVATE-PASSWORD\n  - name: Cached\n    server: PRIVATE-CACHED.invalid\n  - name: Domain\n    server: PRIVATE-UNRESOLVED.invalid\n  - name: Local\n    server: 192.168.50.5\n")
	mapGeoWrite(t, hosts, "1.1.1.1 PRIVATE-CACHED.invalid\n")
	b := &Backend{opts: Options{ConfigFile: config, GeoHostsFile: hosts, GeoProviderRoot: root, GeoDBFile: filepath.Join(root, "missing.mmdb")}}
	nodes := []domain.Object{{"name": "Literal"}, {"name": "Cached"}, {"name": "Domain"}, {"name": "Local"}, {"name": "Absent"}}
	b.mapLocations(nodes)
	want := []string{"database-unavailable", "database-unavailable", "endpoint-unresolved", "endpoint-nonpublic", "endpoint-unavailable"}
	for index, node := range nodes {
		location := domain.Obj(node["location"])
		if location["precision"] != want[index] || location["status"] != "unlocated" {
			t.Fatalf("unavailable source had an incorrect explicit reason: %v", location)
		}
	}
	raw, _ := json.Marshal(nodes)
	for _, secret := range []string{"PRIVATE", "8.8.8.8", "1.1.1.1", "192.168.50.5", "server", "password"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("public node summary leaked %s", secret)
		}
	}
}

func TestMapPrivateInputRejectsSymlinksWritableAndCorruptedDatabase(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "private.yaml")
	link := filepath.Join(root, "link.yaml")
	mapGeoWrite(t, target, "proxies:\n  - name: Private\n    server: 8.8.8.8\n")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if doc := mapPrivateDocument(link); len(doc) != 0 {
		t.Fatal("private endpoint parser followed a symbolic link")
	}
	if db := mapOpenGeoDB(link); db != nil {
		db.Close()
		t.Fatal("database opener followed a symbolic link")
	}
	if err := os.Chmod(target, 0666); err != nil {
		t.Fatal(err)
	}
	if doc := mapPrivateDocument(target); len(doc) != 0 {
		t.Fatal("private endpoint parser accepted a writable configuration")
	}
	corrupt := filepath.Join(root, "corrupt.mmdb")
	mapGeoWrite(t, corrupt, "PRIVATE-CORRUPTED-DATABASE")
	if db := mapOpenGeoDB(corrupt); db != nil {
		db.Close()
		t.Fatal("database opener accepted a corrupt database")
	}
}

func TestMapGeoLabelsExcludeTerminalControlsAndUnboundedValues(t *testing.T) {
	for _, input := range []string{"\x1b[31mPrivate", "City\nName", "\u202eCity", strings.Repeat("x", 161)} {
		if text := mapGeoText(input); text != "" {
			t.Fatal("untrusted location text can change terminal presentation")
		}
	}
}

func TestMapFlatIPDatabaseCompatibleWithoutExposingRawRecord(t *testing.T) {
	db := &mapFakeGeoDB{record: domain.Object{
		"country_code": "jp", "country_name": "Japan", "city": "Tokyo", "latitude": 35.68, "longitude": 139.76,
		"timezone": "Asia/Tokyo", "server": "PRIVATE-SERVER", "ip": "8.8.8.8", "password": "PRIVATE-PASSWORD",
	}}
	location := mapIPLocation(db, netip.MustParseAddr("8.8.8.8"))
	want := domain.Object{"country_code": "JP", "country": "Japan", "city": "Tokyo", "latitude": 35.68, "longitude": 139.76, "source": "ip-offline", "status": "located", "precision": "city-estimate"}
	if !reflect.DeepEqual(location, want) {
		t.Fatalf("flat city database projection differs: %v", location)
	}
	withoutCountry := mapIPLocation(&mapFakeGeoDB{record: domain.Object{"latitude": 35.68, "longitude": 139.76}}, netip.MustParseAddr("8.8.8.8"))
	if withoutCountry["status"] != "located" || withoutCountry["country_code"] != "" {
		t.Fatal("explicit flat coordinates require an invented country")
	}
	unsafe := mapIPLocation(&mapFakeGeoDB{record: domain.Object{"country_code": "\x1b[31mJP", "country_name": "Japan\nSECRET", "city": "\u202eTokyo", "latitude": 35.68, "longitude": 139.76}}, netip.MustParseAddr("8.8.8.8"))
	if unsafe["country_code"] != "" || unsafe["country"] != "" || unsafe["city"] != "" || unsafe["status"] != "located" {
		t.Fatal("flat database labels can alter terminal presentation")
	}
}

func TestMapBase64URIProviderProjectsOnlyNamesAndServers(t *testing.T) {
	root := t.TempDir()
	config, provider := filepath.Join(root, "config.yaml"), filepath.Join(root, "subscription.yaml")
	trojanName := "🇯🇵【亚洲】新加坡02丨Trojan"
	vmess, _ := json.Marshal(domain.Object{"v": "2", "ps": "日本 VMess", "add": "1.1.1.1", "port": "443", "id": "PRIVATE-UUID", "aid": "0"})
	legacySS := base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:PRIVATE/SS@PASSWORD@8.8.4.4:443"))
	userSS := base64.RawStdEncoding.EncodeToString([]byte("aes-256-gcm:PRIVATE-SS-PASSWORD"))
	text := "trojan://PRIVATE-TROJAN-PASSWORD@8.8.8.8:443?allowInsecure=1#" + url.PathEscape(trojanName) + "\n" +
		"vmess://" + base64.RawStdEncoding.EncodeToString(vmess) + "\n" +
		"ss://" + legacySS + "#Legacy%20SS\n" +
		"ss://" + userSS + "@2606:4700:4700::1111:443#invalid-unbracketed-ipv6\n" +
		"ss://" + userSS + "@[2001:4860:4860::8888]:443#SS%20IPv6\n" +
		"hysteria2://PRIVATE-HY2-PASSWORD@PRIVATE-HY2-DOMAIN.invalid:443#HY2%20Node\n" +
		"vless://PRIVATE-VLESS-UUID@9.9.9.9:443?security=tls#VLESS%20Node\n"
	mapGeoWrite(t, provider, base64.StdEncoding.EncodeToString([]byte(text)))
	mapGeoWrite(t, config, "proxy-providers:\n  subscription:\n    path: subscription.yaml\n")
	endpoints := mapReadEndpoints(config, root)
	for name, server := range map[string]string{trojanName: "8.8.8.8", "日本 VMess": "1.1.1.1", "Legacy SS": "8.8.4.4", "SS IPv6": "2001:4860:4860::8888", "HY2 Node": "private-hy2-domain.invalid", "VLESS Node": "9.9.9.9"} {
		if endpoint := endpoints[name]; endpoint.server != server || endpoint.ambiguous {
			t.Errorf("URI provider did not privately decode endpoint for %s", name)
		}
	}
	rows := mapReadProxyRows(provider, root)
	for _, row := range rows {
		if len(row) != 2 {
			t.Fatal("private URI projection retained protocol credentials")
		}
	}
	nodes := []domain.Object{{"name": trojanName}, {"name": "日本 VMess"}, {"name": "Legacy SS"}, {"name": "HY2 Node"}, {"name": "VLESS Node"}}
	b := &Backend{opts: Options{ConfigFile: config, GeoProviderRoot: root}}
	b.mapLocations(nodes)
	raw, _ := json.Marshal(nodes)
	for _, secret := range []string{"PRIVATE", "8.8.8.8", "1.1.1.1", "8.8.4.4", "9.9.9.9", "password", "uuid", "server"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("URI provider credentials or endpoints entered public location data: %s", secret)
		}
	}
}

func TestMapURIProvidersAcceptYAMLStringAndPlainRowsAndIgnoreBadFormats(t *testing.T) {
	root := t.TempDir()
	link := "trojan://PRIVATE-PASSWORD@8.8.8.8:443#%E9%A6%99%E6%B8%AF%20Node"
	encoded := base64.RawURLEncoding.EncodeToString([]byte(link + "\n"))
	for _, text := range []string{link, encoded, "\"" + encoded + "\"", "|\n  " + link + "\n"} {
		path := filepath.Join(root, "provider.yaml")
		mapGeoWrite(t, path, text)
		rows := mapReadProxyRows(path, root)
		if len(rows) != 1 || rows[0]["name"] != "香港 Node" || rows[0]["server"] != "8.8.8.8" {
			t.Fatalf("provider string representation lost endpoint: %v", rows)
		}
	}
	for _, line := range []string{"", "malformed-base64", "vmess://not-base64#VMess", "vmess://e30=", "trojan://PRIVATE@8.8.8.8:443", "trojan://PRIVATE@:443#Empty", "ss://not-base64#SS", "unsupported://8.8.8.8:443#Node", "https://PRIVATE/example#NotAnEndpoint", strings.Repeat("x", 64*1024+1)} {
		if row := mapURIEndpoint(line); row != nil {
			t.Errorf("bad URI should not contribute a node: %q", line[:min(100, len(line))])
		}
	}
}

func TestMapProviderFileOwnerPolicyAllowsOnlyCurrentOrTrustedCoreOwner(t *testing.T) {
	current := uint32(os.Geteuid())
	core, other := current+1, current+2
	for _, test := range []struct {
		name    string
		mode    os.FileMode
		size    int64
		owner   uint32
		trusted bool
		want    bool
	}{
		{"current owner", 0600, 16, current, false, true},
		{"core owner", 0600, 16, core, true, true},
		{"core readable group", 0640, 16, core, true, true},
		{"untrusted core", 0600, 16, core, false, false},
		{"unrelated owner", 0600, 16, other, true, false},
		{"group writable", 0620, 16, core, true, false},
		{"world writable", 0602, 16, core, true, false},
		{"directory", os.ModeDir | 0700, 16, core, true, false},
		{"symlink", os.ModeSymlink | 0600, 16, core, true, false},
		{"pipe", os.ModeNamedPipe | 0600, 16, core, true, false},
		{"too large", 0600, 10*1024*1024 + 1, core, true, false},
		{"exact limit", 0600, 10 * 1024 * 1024, core, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := mapProviderFileAllowed(test.mode, test.size, test.owner, core, test.trusted); got != test.want {
				t.Fatalf("core provider ownership policy returned %t, want %t", got, test.want)
			}
		})
	}
}

func TestMapProviderReaderRejectsUntrustedWorkingDirectoryAndUnsafeFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "provider.yaml")
	link := filepath.Join(root, "provider-link.yaml")
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	mapGeoWrite(t, path, "proxies:\n  - name: Alpha\n    server: 8.8.8.8\n")
	if uid, trusted := mapTrustedProviderUID(root); !trusted || uid != uint32(os.Geteuid()) {
		t.Fatal("private core working directory did not establish its owner")
	}
	if rows := mapReadProxyRows(path, root); len(rows) != 1 {
		t.Fatal("safe current-owned provider was rejected")
	}
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if rows := mapReadProxyRows(link, root); len(rows) != 0 {
		t.Fatal("provider reader followed a symbolic link")
	}
	rootLink := filepath.Join(t.TempDir(), "core-link")
	if err := os.Symlink(root, rootLink); err != nil {
		t.Fatal(err)
	}
	if _, trusted := mapTrustedProviderUID(rootLink); trusted {
		t.Fatal("symbolic-link working directory established a trusted owner")
	}
	if err := os.Chmod(root, 0777); err != nil {
		t.Fatal(err)
	}
	if _, trusted := mapTrustedProviderUID(root); trusted {
		t.Fatal("writable working directory established a trusted owner")
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if rows := mapReadProxyRows(path, root); len(rows) != 0 {
		t.Fatal("provider reader accepted a writable provider")
	}
}
