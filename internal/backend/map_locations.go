package backend

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"

	"github.com/oschwald/maxminddb-golang"
	"gopkg.in/yaml.v3"
	"mihomo-tui/internal/domain"
)

const mapGeoFileLimit = 256 * 1024 * 1024

// mapEndpoint stays private: the map receives only a geographic projection.
type mapEndpoint struct {
	server    string
	ambiguous bool
}

type mapGeoLookup interface {
	Lookup(net.IP, any) error
}

func mapPrivateDocument(path string) domain.Object {
	raw, err := domain.PrivateRead(path, 10*1024*1024, false)
	if err != nil {
		return nil
	}
	var doc domain.Object
	if yaml.Unmarshal(raw, &doc) != nil {
		return nil
	}
	return doc
}

func mapProviderPath(root, path string) string {
	if path == "" || strings.ContainsRune(path, 0) {
		return ""
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if root == "" {
		return ""
	}
	base, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	target := filepath.Join(base, path)
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return target
}

func mapEndpointName(server string) string {
	server = strings.ToLower(strings.TrimSpace(server))
	if ip, err := netip.ParseAddr(strings.Trim(server, "[]")); err == nil {
		return ip.Unmap().String()
	}
	return strings.TrimSuffix(server, ".")
}

func mapDecodeSubscription(text string) ([]byte, bool) {
	if len(text) > 10*1024*1024 {
		return nil, false
	}
	text = strings.Join(strings.Fields(text), "")
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if decoded, err := encoding.DecodeString(text); err == nil {
			return decoded, true
		}
	}
	return nil, false
}

// URI subscriptions are decoded only in this private projection. Passwords,
// UUIDs and complete links are never copied into a public node record.
func mapURIEndpoint(line string) domain.Object {
	line = strings.TrimSpace(line)
	if len(line) == 0 || len(line) > 64*1024 {
		return nil
	}
	scheme, body, found := strings.Cut(line, "://")
	if !found {
		return nil
	}
	scheme = strings.ToLower(scheme)
	if scheme == "vmess" {
		body, _, _ = strings.Cut(body, "#")
		raw, ok := mapDecodeSubscription(body)
		if !ok {
			return nil
		}
		var doc domain.Object
		if json.Unmarshal(raw, &doc) != nil {
			return nil
		}
		name, validName := doc["ps"].(string)
		server, validServer := doc["add"].(string)
		if !validName || !validServer || name == "" || server == "" {
			return nil
		}
		return domain.Object{"name": name, "server": server}
	}
	switch scheme {
	case "trojan", "vless", "ss", "tuic", "hysteria", "hysteria2", "hy2", "socks", "socks5", "http", "https":
	default:
		return nil
	}
	if scheme == "ss" {
		address, fragment, fragmentFound := strings.Cut(body, "#")
		if !strings.Contains(address, "@") {
			decoded, ok := mapDecodeSubscription(address)
			if !ok {
				return nil
			}
			decodedAddress := string(decoded)
			at := strings.LastIndex(decodedAddress, "@")
			if at < 0 || at+1 >= len(decodedAddress) {
				return nil
			}
			line = "ss://" + decodedAddress[at+1:]
			if fragmentFound {
				line += "#" + fragment
			}
		}
	}
	link, err := url.Parse(line)
	if err != nil || link.Hostname() == "" || link.Fragment == "" || link.Path != "" && link.Path != "/" {
		return nil
	}
	return domain.Object{"name": link.Fragment, "server": link.Hostname()}
}

func mapURIProxyRows(text string) []domain.Object {
	text = strings.TrimSpace(text)
	if len(text) == 0 || len(text) > 10*1024*1024 {
		return nil
	}
	if !strings.Contains(text, "://") {
		if decoded, ok := mapDecodeSubscription(text); ok {
			text = string(decoded)
		}
	}
	rows := []domain.Object{}
	for index, line := range strings.Split(text, "\n") {
		if index >= 10000 {
			break
		}
		if endpoint := mapURIEndpoint(line); endpoint != nil {
			rows = append(rows, endpoint)
		}
	}
	return rows
}

func mapTrustedProviderUID(root string) (uint32, bool) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode()&022 != 0 {
		return 0, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return stat.Uid, true
}

func mapProviderFileAllowed(mode os.FileMode, size int64, ownerUID, trustedUID uint32, trustedRoot bool) bool {
	return mode.IsRegular() && mode&022 == 0 && size >= 0 && size <= 10*1024*1024 &&
		(int(ownerUID) == os.Geteuid() || trustedRoot && ownerUID == trustedUID)
}

// Core-owned provider caches are allowed only when their owner matches the
// explicitly selected, non-writable core working directory. This exception is
// local to provider reads; controller/configuration reads retain PrivateRead.
func mapReadProviderData(path, providerRoot string) []byte {
	trustedUID, trustedRoot := mapTrustedProviderUID(providerRoot)
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !mapProviderFileAllowed(info.Mode(), info.Size(), stat.Uid, trustedUID, trustedRoot) {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, 10*1024*1024+1))
	if err != nil || len(raw) > 10*1024*1024 {
		return nil
	}
	return raw
}

func mapReadProxyRows(path, providerRoot string) []domain.Object {
	raw := mapReadProviderData(path, providerRoot)
	if len(raw) == 0 {
		return nil
	}
	var payload any
	if yaml.Unmarshal(raw, &payload) == nil {
		switch payload := payload.(type) {
		case map[string]any:
			return domain.Rows(payload["proxies"])
		case string:
			return mapURIProxyRows(payload)
		}
	}
	return mapURIProxyRows(string(raw))
}

func mapReadEndpoints(configFile, providerRoot string) map[string]mapEndpoint {
	doc := mapPrivateDocument(configFile)
	endpoints := map[string]mapEndpoint{}
	count := 0
	add := func(rows []domain.Object) {
		for _, row := range rows {
			count++
			if count > 10000 {
				return
			}
			name, server := domain.Str(row["name"]), mapEndpointName(domain.Str(row["server"]))
			if name == "" || server == "" || len(server) > 253 {
				continue
			}
			previous, exists := endpoints[name]
			if exists && previous.server != server {
				previous.ambiguous = true
				endpoints[name] = previous
			} else if !exists {
				endpoints[name] = mapEndpoint{server: server}
			}
		}
	}
	add(domain.Rows(doc["proxies"]))
	providers := domain.Obj(doc["proxy-providers"])
	visited := map[string]bool{configFile: true}
	for _, value := range providers {
		if len(visited) >= 128 || count >= 10000 {
			break
		}
		path := mapProviderPath(providerRoot, domain.Str(domain.Obj(value)["path"]))
		if path == "" || visited[path] {
			continue
		}
		visited[path] = true
		add(mapReadProxyRows(path, providerRoot))
	}
	return endpoints
}

var mapNonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
}

func mapPublicIP(server string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(strings.Trim(server, "[]"))
	if err != nil || ip.Zone() != "" {
		return netip.Addr{}, false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return netip.Addr{}, false
	}
	for _, prefix := range mapNonPublicPrefixes {
		if prefix.Contains(ip) {
			return netip.Addr{}, false
		}
	}
	return ip, true
}

// mapCachedHosts only reads an existing hosts file. It never performs DNS.
func mapCachedHosts(path string) map[string]netip.Addr {
	hosts := map[string]netip.Addr{}
	ambiguous := map[string]bool{}
	raw, err := domain.PrivateRead(path, 1024*1024, false)
	if err != nil {
		return hosts
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		ip, valid := mapPublicIP(fields[0])
		if !valid {
			continue
		}
		for _, name := range fields[1:] {
			name = mapEndpointName(name)
			if previous, exists := hosts[name]; exists && previous != ip {
				ambiguous[name] = true
			}
			hosts[name] = ip
		}
	}
	for name := range ambiguous {
		delete(hosts, name)
	}
	return hosts
}

func mapGeoText(value any) string {
	text, ok := value.(string)
	if !ok || len(text) > 160 {
		return ""
	}
	for _, r := range text {
		if unicode.IsControl(r) || r == '\u202e' || r == '\u202d' || r == '\u2066' || r == '\u2067' || r == '\u2068' || r == '\u2069' {
			return ""
		}
	}
	return strings.TrimSpace(text)
}

func mapGeoName(value any) string {
	names := domain.Obj(value)
	if name := mapGeoText(names["zh-CN"]); name != "" {
		return name
	}
	return mapGeoText(names["en"])
}

func mapGeoNumber(value any) (float64, bool) {
	var number float64
	switch value := value.(type) {
	case float64:
		number = value
	case float32:
		number = float64(value)
	default:
		return 0, false
	}
	return number, !math.IsNaN(number) && !math.IsInf(number, 0)
}

func mapUnknownLocation(reason string) domain.Object {
	return domain.Object{"status": "unlocated", "source": "ip-offline", "precision": reason}
}

func mapIPLocation(db mapGeoLookup, ip netip.Addr) domain.Object {
	if db == nil {
		return mapUnknownLocation("database-unavailable")
	}
	var record domain.Object
	if db.Lookup(net.IP(ip.AsSlice()), &record) != nil || len(record) == 0 {
		return mapUnknownLocation("database-no-match")
	}
	country := domain.Obj(record["country"])
	code := strings.ToUpper(mapGeoText(country["iso_code"]))
	if code == "" {
		code = strings.ToUpper(mapGeoText(record["country_code"]))
	}
	if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		code = ""
	}
	out := mapUnknownLocation("country-only")
	countryName, cityName := mapGeoName(country["names"]), mapGeoName(domain.Obj(record["city"])["names"])
	if countryName == "" {
		countryName = mapGeoText(record["country_name"])
	}
	if cityName == "" {
		cityName = mapGeoText(record["city"])
	}
	out["country_code"], out["country"], out["city"] = code, countryName, cityName
	coordinates := domain.Obj(record["location"])
	lat, validLat := mapGeoNumber(coordinates["latitude"])
	lon, validLon := mapGeoNumber(coordinates["longitude"])
	if !validLat && !validLon && len(coordinates) == 0 {
		lat, validLat = mapGeoNumber(record["latitude"])
		lon, validLon = mapGeoNumber(record["longitude"])
	}
	if validLat && validLon && lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 {
		out["latitude"], out["longitude"] = lat, lon
		out["status"], out["precision"] = "located", "city-estimate"
	}
	return out
}

// The descriptor is validated before the reader maps it. Opening through our
// own descriptor also prevents a path replacement from bypassing O_NOFOLLOW.
// mmap reads only the queried database pages instead of copying a city database
// into the UI process on every refresh.
func mapOpenGeoDB(path string) *maxminddb.Reader {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > mapGeoFileLimit || info.Mode()&022 != 0 {
		return nil
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Geteuid() {
		return nil
	}
	db, err := maxminddb.Open(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		return nil
	}
	return db
}

func (b *Backend) mapLocations(nodes []domain.Object) {
	endpoints := mapReadEndpoints(b.opts.ConfigFile, b.opts.GeoProviderRoot)
	hosts := mapCachedHosts(b.opts.GeoHostsFile)
	db := mapOpenGeoDB(b.opts.GeoDBFile)
	if db != nil {
		defer db.Close()
	}
	for _, node := range nodes {
		endpoint, found := endpoints[domain.Str(node["name"])]
		location := mapUnknownLocation("endpoint-unavailable")
		if endpoint.ambiguous {
			location = mapUnknownLocation("endpoint-ambiguous")
		} else if found {
			ip, valid := mapPublicIP(endpoint.server)
			if !valid {
				if _, literalErr := netip.ParseAddr(strings.Trim(endpoint.server, "[]")); literalErr == nil {
					location = mapUnknownLocation("endpoint-nonpublic")
				} else {
					ip, valid = hosts[endpoint.server]
					location = mapUnknownLocation("endpoint-unresolved")
				}
			}
			if valid {
				if db == nil {
					location = mapUnknownLocation("database-unavailable")
				} else {
					location = mapIPLocation(db, ip)
				}
			}
		}
		node["location"] = location
	}
}
