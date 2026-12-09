package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsUnsafeMethod(t *testing.T) {
	unsafe := []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch}
	for _, m := range unsafe {
		if !isUnsafeMethod(m) {
			t.Errorf("%s 应判定为写操作", m)
		}
	}
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		if isUnsafeMethod(m) {
			t.Errorf("%s 不应判定为写操作", m)
		}
	}
}

func TestRequestIsHTTPS(t *testing.T) {
	plain := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	if requestIsHTTPS(plain) {
		t.Error("纯 HTTP 请求不应判定为 HTTPS")
	}
	proxied := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	proxied.Header.Set("X-Forwarded-Proto", "https")
	if !requestIsHTTPS(proxied) {
		t.Error("反向代理转发 https 时应判定为 HTTPS")
	}
	multi := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	multi.Header.Set("X-Forwarded-Proto", "https, http")
	if !requestIsHTTPS(multi) {
		t.Error("多值 X-Forwarded-Proto 应取第一个")
	}
}
