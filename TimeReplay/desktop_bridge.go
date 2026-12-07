package main

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
)

//go:embed desktop_bridge.js
var desktopBridge string

type desktopReply struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

// Only the embedded page receives the session key. Reuse the same handlers
// as the HTTP tests, dispatching directly without opening a socket.
func (a *app) desktopRequest(key, method, target string, headers map[string]string, body string, binary bool) (desktopReply, error) {
	u, err := url.ParseRequestURI(target)
	if key != a.nonce || err != nil || u.IsAbs() || !strings.HasPrefix(u.Path, "/api/") ||
		(method != http.MethodGet && method != http.MethodPost) {
		return desktopReply{}, errors.New("invalid desktop request")
	}
	data := []byte(body)
	if binary {
		if u.Path != "/api/import/upload/chunk" || len(body) > base64.StdEncoding.EncodedLen(16<<20) {
			return desktopReply{}, errors.New("invalid upload chunk")
		}
		data, err = base64.StdEncoding.DecodeString(body)
		if err != nil {
			return desktopReply{}, err
		}
	}
	req, err := http.NewRequest(method, "http://"+a.host+target, bytes.NewReader(data))
	if err != nil {
		return desktopReply{}, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	result := httptest.NewRecorder()
	a.ServeHTTP(result, req)
	return desktopReply{result.Code, result.Body.String()}, nil
}
