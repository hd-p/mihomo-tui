package profiles

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	"mihomo-tui/internal/domain"
)

var managedKeys = []string{"external-controller", "secret", "mixed-port", "port", "socks-port", "redir-port", "tproxy-port", "allow-lan", "bind-address", "tun"}
var runtimeKeys = []string{"mode", "allow-lan", "bind-address", "mixed-port", "port", "socks-port", "redir-port", "tproxy-port", "ipv6", "log-level"}

type yamlDocument struct {
	node   *yaml.Node
	object domain.Object
}

func parseDocument(b []byte) (*yamlDocument, error) {
	bad := errors.New("YAML 配置格式无效、重复、过深或超过大小限制")
	if len(b) == 0 || int64(len(b)) > maxConfig || !utf8.Valid(b) {
		return nil, bad
	}
	var n yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(b))
	if dec.Decode(&n) != nil || len(n.Content) != 1 || n.Content[0].Kind != yaml.MappingNode || len(n.Content[0].Content) == 0 {
		return nil, bad
	}
	var extra yaml.Node
	if e := dec.Decode(&extra); e != io.EOF {
		return nil, bad
	}
	budget := 200000
	var walk func(*yaml.Node, map[*yaml.Node]bool, int) bool
	walk = func(n *yaml.Node, stack map[*yaml.Node]bool, depth int) bool {
		budget--
		if n == nil || depth > 64 || budget < 0 || stack[n] {
			return false
		}
		stack[n] = true
		defer delete(stack, n)
		if n.Kind == yaml.AliasNode {
			return walk(n.Alias, stack, depth+1)
		}
		if n.Kind == yaml.MappingNode {
			keys := map[string]bool{}
			for i := 0; i < len(n.Content); i += 2 {
				k := n.Content[i]
				if k.Kind != yaml.ScalarNode || keys[k.Value] {
					return false
				}
				keys[k.Value] = true
			}
		}
		for _, c := range n.Content {
			if !walk(c, stack, depth+1) {
				return false
			}
		}
		return true
	}
	if !walk(&n, map[*yaml.Node]bool{}, 0) {
		return nil, bad
	}
	for i := 0; i < len(n.Content[0].Content); i += 2 {
		if n.Content[0].Content[i].Tag != "!!str" {
			return nil, bad
		}
	}
	var o domain.Object
	if n.Decode(&o) != nil || len(o) == 0 {
		return nil, bad
	}
	for _, key := range []string{"proxies", "proxy-groups", "rules"} {
		if v, ok := o[key]; ok && v != nil {
			if _, ok := v.([]any); !ok {
				return nil, bad
			}
		}
	}
	for _, key := range []string{"proxy-providers", "rule-providers", "tun"} {
		if v, ok := o[key]; ok && v != nil {
			if _, ok := v.(map[string]any); !ok {
				return nil, bad
			}
		}
	}
	for _, key := range []string{"proxies", "proxy-groups"} {
		for _, v := range anyRows(o[key]) {
			p, ok := v.(map[string]any)
			if !ok {
				return nil, bad
			}
			name, ok := p["name"].(string)
			if !ok || name == "" {
				return nil, bad
			}
		}
	}
	return &yamlDocument{&n, o}, nil
}
func anyRows(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}
func nodeOnly(o domain.Object) bool {
	if len(anyRows(o["proxies"])) == 0 && len(domain.Obj(o["proxy-providers"])) == 0 {
		return false
	}
	for k := range o {
		if k != "proxies" && k != "proxy-providers" && k != "subscription-userinfo" {
			return false
		}
	}
	return true
}
func replaceTop(b []byte, changes domain.Object) ([]byte, error) {
	d, e := parseDocument(b)
	if e != nil {
		return nil, e
	}
	top := d.node.Content[0]
	for k, v := range changes {
		var replacement yaml.Node
		if e := replacement.Encode(v); e != nil {
			return nil, errors.New("无法生成候选配置")
		}
		found := false
		for i := 0; i < len(top.Content); i += 2 {
			if top.Content[i].Value == k {
				replacement.Anchor = top.Content[i+1].Anchor
				replacement.Style = top.Content[i+1].Style
				replacement.HeadComment = top.Content[i+1].HeadComment
				replacement.LineComment = top.Content[i+1].LineComment
				replacement.FootComment = top.Content[i+1].FootComment
				top.Content[i+1] = &replacement
				found = true
				break
			}
		}
		if !found {
			top.Content = append(top.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, &replacement)
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if e = enc.Encode(d.node); e != nil {
		return nil, errors.New("无法生成候选配置")
	}
	_ = enc.Close()
	out := buf.Bytes()
	if _, e = parseDocument(out); e != nil {
		return nil, e
	}
	return out, nil
}
func (m *Manager) current() (*fileSnapshot, domain.Object, error) {
	s, e := snapshot(m.o.ConfigFile, false, os.Geteuid(), maxConfig)
	if e != nil {
		return nil, nil, e
	}
	if s == nil {
		return nil, nil, errors.New("当前核心配置不存在")
	}
	d, e := parseDocument(s.Data)
	if e != nil {
		return nil, nil, e
	}
	return s, d.object, nil
}
func (m *Manager) archiveCurrent() (domain.Object, error) {
	s, e := snapshot(m.o.ConfigFile, false, os.Geteuid(), maxConfig)
	if e != nil {
		return nil, e
	}
	if s != nil {
		if d, e := parseDocument(s.Data); e == nil {
			return d.object, nil
		}
	}
	return domain.Object{"external-controller": "127.0.0.1:9090", "secret": m.o.ValidationSecret, "mixed-port": 7890, "allow-lan": false, "bind-address": "127.0.0.1", "tun": domain.Object{"enable": false}}, nil
}
func (m *Manager) render(b []byte, current domain.Object) ([]byte, error) {
	d, e := parseDocument(b)
	if e != nil {
		return nil, e
	}
	if current == nil {
		_, current, e = m.current()
		if e != nil {
			return nil, e
		}
	}
	changes := domain.Object{"external-controller": "127.0.0.1:9090", "mixed-port": 7890, "allow-lan": false, "bind-address": "127.0.0.1"}
	for k := range changes {
		if v, ok := current[k]; ok {
			changes[k] = v
		}
	}
	for _, k := range []string{"port", "socks-port", "redir-port", "tproxy-port"} {
		_, host := current[k]
		_, candidate := d.object[k]
		if host || candidate {
			changes[k] = 0
			if host {
				changes[k] = current[k]
			}
		}
	}
	if s, ok := current["secret"]; ok {
		changes["secret"] = s
	}
	if m.o.ValidationSecret != "" {
		changes["secret"] = m.o.ValidationSecret
	}
	tun := domain.Clone(domain.Obj(current["tun"]))
	tun["enable"] = false
	changes["tun"] = tun
	if nodeOnly(d.object) {
		names := []any{}
		for _, p := range domain.Rows(d.object["proxies"]) {
			names = append(names, p["name"])
		}
		names = append(names, "DIRECT")
		g := domain.Object{"name": "PROXY", "type": "select", "proxies": names}
		if providers := domain.Obj(d.object["proxy-providers"]); len(providers) > 0 {
			uses := []any{}
			for k := range providers {
				uses = append(uses, k)
			}
			sort.Slice(uses, func(i, j int) bool { return uses[i].(string) < uses[j].(string) })
			g["use"] = uses
		}
		changes["proxy-groups"] = []domain.Object{g}
		changes["rules"] = []string{"MATCH,PROXY"}
	}
	return replaceTop(b, changes)
}
func (m *Manager) validate(ctx context.Context, b, provider []byte) error {
	if _, e := parseDocument(b); e != nil {
		return e
	}
	name := filepath.Join(m.o.Root, ".candidate-"+newID()+".yaml")
	defer os.Remove(name)
	if provider != nil {
		if _, e := parseDocument(provider); e != nil {
			return e
		}
		temp := filepath.Join(m.o.Root, ".provider-"+newID()+".yaml")
		defer os.Remove(temp)
		if e := m.privateWrite(temp, provider); e != nil {
			return e
		}
		d, _ := parseDocument(b)
		providers := domain.Clone(domain.Obj(d.object["proxy-providers"]))
		p := domain.Obj(providers["subscription"])
		if len(p) == 0 {
			return errors.New("原始文件订阅包装无效")
		}
		p["path"] = temp
		providers["subscription"] = p
		var e error
		b, e = replaceTop(b, domain.Object{"proxy-providers": providers})
		if e != nil {
			return e
		}
	}
	if e := m.privateWrite(name, b); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var e error
	if m.validator != nil {
		e = m.validator(ctx, name)
	} else {
		cmd := exec.CommandContext(ctx, m.o.CoreBinary, "-t", "-d", "/var/lib/mihomo", "-f", name)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		e = cmd.Run()
	}
	if e != nil {
		return errors.New("核心配置校验失败，之前的配置保持不变")
	}
	return nil
}
func (m *Manager) prepared(item domain.Object, raw, provider []byte, current domain.Object) ([]byte, []byte, error) {
	id := domain.Str(item["id"])
	var e error
	if raw == nil {
		raw, e = m.raw(id, "config.yaml")
		if e != nil {
			return nil, nil, e
		}
	}
	rendered, e := m.render(raw, current)
	if e != nil {
		return nil, nil, e
	}
	if domain.Bool(item["wrapper_provider"]) {
		d, _ := parseDocument(raw)
		p := domain.Obj(domain.Obj(d.object["proxy-providers"])["subscription"])
		if p["type"] != "file" || p["path"] != m.o.ProviderFile {
			return nil, nil, errors.New("原始文件订阅包装已经变化，请重新导入完整配置")
		}
		if provider == nil {
			provider, e = m.raw(id, "subscription.yaml")
			if e != nil {
				return nil, nil, e
			}
		}
	}
	return rendered, provider, nil
}
func validateURL(s string) (string, error) { return validateURLDepth(s, 0) }
func validateURLDepth(s string, depth int) (string, error) {
	bad := errors.New("订阅链接格式无效，仅支持无用户名密码的单行 HTTPS 地址")
	if s == "" || len(s) > 16384 || depth > 4 {
		return "", bad
	}
	for _, r := range s {
		if r <= 32 || r == 127 {
			return "", bad
		}
	}
	u, e := url.Parse(s)
	if e != nil {
		return "", bad
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "clash" || scheme == "clashmeta" || scheme == "flclash" {
		q, e := url.ParseQuery(u.RawQuery)
		if e != nil || u.Host != "install-config" || (u.Path != "" && u.Path != "/") || len(q["url"]) != 1 {
			return "", bad
		}
		return validateURLDepth(q["url"][0], depth+1)
	}
	if scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return "", bad
	}
	if p := u.Port(); p != "" {
		n, e := strconv.Atoi(p)
		if e != nil || n < 1 || n > 65535 {
			return "", bad
		}
	}
	return s, nil
}
func quota(header string) domain.Object {
	if len(header) > 16384 {
		return nil
	}
	q := domain.Object{}
	for _, s := range strings.Split(header, ";") {
		kv := strings.SplitN(strings.TrimSpace(s), "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(kv[0]))
		if k != "upload" && k != "download" && k != "total" && k != "expire" {
			continue
		}
		n, e := strconv.ParseInt(strings.TrimSpace(kv[1]), 10, 64)
		if e == nil && n >= 0 {
			q[k] = n
		}
	}
	return cleanQuota(q)
}
func cleanQuota(v any) domain.Object {
	o := domain.Obj(v)
	q := domain.Object{}
	for _, k := range []string{"upload", "download", "total", "expire"} {
		if n, ok := o[k]; ok {
			switch n.(type) {
			case int, int32, int64, uint64, float32, float64:
			default:
				continue
			}
			f := domain.Num(n)
			if f >= 0 && f < 9.223372036854776e18 && f == float64(int64(f)) {
				if _, isBool := n.(bool); !isBool {
					q[k] = int64(f)
				}
			}
		}
	}
	if len(q) == 0 {
		return nil
	}
	up, u := q["upload"]
	down, d := q["download"]
	if u && d {
		used := domain.Num(up) + domain.Num(down)
		q["used"] = used
		if total := domain.Num(q["total"]); total > 0 {
			q["remaining"] = max(float64(0), total-used)
		}
	}
	if exp := domain.Num(q["expire"]); exp > 0 && exp < 253402300800 {
		q["expires_at"] = time.Unix(int64(exp), 0).UTC().Format(time.RFC3339)
	}
	return q
}
func (m *Manager) download(ctx context.Context, s string) ([]byte, domain.Object, error) {
	u, e := validateURL(s)
	if e != nil {
		return nil, nil, e
	}
	transport := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 15 * time.Second}).DialContext, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 15 * time.Second}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("重定向过多")
		}
		_, e := validateURL(req.URL.String())
		return e
	}}
	if m.httpClient != nil {
		client = m.httpClient
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if e != nil {
		return nil, nil, errors.New("订阅链接无效")
	}
	req.Header.Set("User-Agent", "mihomo")
	resp, e := client.Do(req)
	if e != nil {
		return nil, nil, errors.New("订阅下载失败，请检查网络、链接有效期和 HTTPS 证书")
	}
	defer resp.Body.Close()
	if resp.Request != nil {
		if _, e := validateURL(resp.Request.URL.String()); e != nil {
			return nil, nil, e
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, errors.New("订阅下载失败，请检查链接有效期")
	}
	if resp.ContentLength > maxConfig {
		return nil, nil, errors.New("订阅超过 10 MiB 大小限制")
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, maxConfig+1))
	if e != nil {
		return nil, nil, errors.New("订阅读取失败，原配置保持不变")
	}
	if int64(len(b)) > maxConfig {
		return nil, nil, errors.New("订阅超过 10 MiB 大小限制")
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, nil, errors.New("订阅内容为空，原配置保持不变")
	}
	return b, quota(resp.Header.Get("subscription-userinfo")), nil
}
