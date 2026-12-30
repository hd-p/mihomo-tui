package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type API struct {
	Base, Secret string
	Client       *http.Client
}
type APIError struct{ Kind, Message string }

func (e *APIError) Error() string { return e.Message }
func NewAPI(base, secret string) (*API, error) {
	u, e := url.Parse(base)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("控制接口地址无效")
	}
	if u.Scheme == "http" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
		return nil, errors.New("远程控制接口须使用HTTPS")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &API{Base: strings.TrimRight(base, "/"), Secret: secret, Client: &http.Client{Transport: transport, Timeout: 7 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("控制接口禁止重定向") }}}, nil
}
func (a *API) Request(ctx context.Context, method, path string, payload any, out any) error {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return errors.New("控制接口路径无效")
	}
	var raw []byte
	var e error
	if payload != nil {
		raw, e = json.Marshal(payload)
		if e != nil {
			return errors.New("请求参数无效")
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, a.Base+path, bytes.NewReader(raw))
	if e != nil {
		return errors.New("控制接口请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	if a.Secret != "" {
		req.Header.Set("Authorization", "Bearer "+a.Secret)
	}
	response, e := a.Client.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &APIError{"unreachable", "控制接口失联"}
	}
	defer response.Body.Close()
	if response.StatusCode == 401 || response.StatusCode == 403 {
		return &APIError{"authentication", "控制接口认证失败"}
	}
	if response.StatusCode == 404 {
		return &APIError{"unsupported", "核心未提供此接口"}
	}
	if response.StatusCode == http.StatusGatewayTimeout {
		return &APIError{"timeout", "控制接口请求超时"}
	}
	probe := method == http.MethodGet && (strings.HasPrefix(req.URL.Path, "/proxies/") || strings.HasPrefix(req.URL.Path, "/providers/proxies/")) && (strings.HasSuffix(req.URL.Path, "/delay") || strings.HasSuffix(req.URL.Path, "/healthcheck"))
	if response.StatusCode == http.StatusServiceUnavailable && probe {
		return &APIError{"probe_failed", "测试地址访问失败"}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &APIError{"request", "控制接口拒绝请求"}
	}
	raw, e = io.ReadAll(io.LimitReader(response.Body, 8*1024*1024+1))
	if e != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if e != nil || len(raw) > 8*1024*1024 {
		return &APIError{"invalid_response", "接口响应超过大小限制或读取失败"}
	}
	if len(raw) == 0 || out == nil {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(out) != nil {
		return &APIError{"invalid_response", "接口响应格式无效"}
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return &APIError{"invalid_response", "接口响应包含多余数据"}
	}
	return nil
}
func (a *API) Close() {
	if t, ok := a.Client.Transport.(*http.Transport); ok {
		t.CloseIdleConnections()
	}
}
