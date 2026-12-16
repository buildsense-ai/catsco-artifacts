package webui

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed static/*
var embeddedAssets embed.FS

// Handler returns an http.Handler serving the embedded standalone management UI
// static assets (index.html, styles.css, app.js).
func Handler() http.Handler {
	sub, err := fs.Sub(embeddedAssets, "static")
	if err != nil {
		panic("webui: failed to open embedded static filesystem: " + err.Error())
	}
	return http.FileServer(http.FS(sub))
}

// IndexHandler serves the embedded index.html document directly (used for GET /).
func IndexHandler() http.Handler {
	indexHTML, err := embeddedAssets.ReadFile("static/index.html")
	if err != nil {
		panic("webui: missing embedded static/index.html: " + err.Error())
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(indexHTML)
	})
}
