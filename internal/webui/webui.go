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
	return serveEmbeddedHTML("static/index.html")
}

// CLIAuthHandler serves the embedded browser Device Flow approval page (GET /cli-auth).
func CLIAuthHandler() http.Handler {
	return serveEmbeddedHTML("static/cli-auth.html")
}

func serveEmbeddedHTML(assetPath string) http.Handler {
	doc, err := embeddedAssets.ReadFile(assetPath)
	if err != nil {
		panic("webui: missing embedded " + assetPath + ": " + err.Error())
	}
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(doc)
	})
}
