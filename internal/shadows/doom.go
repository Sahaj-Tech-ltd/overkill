// Package shadows — hidden easter eggs and secret commands.
// DOOM lives here. Accessible only via /doom slash command in the TUI.
package shadows

import (
	"embed"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strconv"
)

// The js-dos 8.5.4 player (js-dos.js, js-dos.css, emulators.js, wdosbox.*,
// wlibzip.*) comes from the npm package js-dos@8.5.4 (https://js-dos.com,
// source https://github.com/caiiiycuk/js-dos) and is GPL-2.0 licensed; its
// license text ships next to it as LICENSE-js-dos-GPL-2.0.txt. doom.jsdos is
// the DOOM shareware bundle (DOOM1.WAD).
//
//go:embed *.wasm *.js *.css *.conf *.json *.jsdos *.txt
var doomFS embed.FS

// PlayerFiles are the files the DOOM page needs from the js-dos player.
var PlayerFiles = []string{"js-dos.js", "js-dos.css", "emulators.js", "wdosbox.js", "wdosbox.wasm", "wlibzip.js", "wlibzip.wasm", "doom.jsdos"}

// MissingPlayerFiles reports which player files are not embedded (empty when
// DOOM can start).
func MissingPlayerFiles() []string {
	var missing []string
	for _, name := range PlayerFiles {
		if _, err := fs.Stat(doomFS, name); err != nil {
			missing = append(missing, name)
		}
	}
	return missing
}

// DoomPage returns an HTML page that loads the js-dos player and auto-starts
// DOOM. pathPrefix keeps every emulator file on this origin, and noCloud turns
// off js-dos's cloud saves and sign-in.
func DoomPage() []byte {
	return []byte(`<!DOCTYPE html>
<html><head><meta charset="UTF-8"><title>DOOM</title>
<link rel="stylesheet" href="/shadows/js-dos.css">
<style>
html,body{margin:0;padding:0;background:#000;height:100%;overflow:hidden}
#dos{width:100vw;height:100vh}
.controls{position:fixed;bottom:10px;left:50%;transform:translateX(-50%);
  color:#888;font:12px monospace;background:rgba(0,0,0,.7);padding:8px 16px;
  border-radius:4px;pointer-events:none;z-index:10}
</style></head><body>
<div class="controls">WASD move · Arrows turn · Ctrl fire · Space use · 1-7 weapons · Shift run</div>
<div id="dos"></div>
<script src="/shadows/js-dos.js"></script>
<script>
Dos(document.getElementById("dos"), {
  url: "/shadows/doom.jsdos",
  pathPrefix: "/shadows/",
  backend: "dosbox",
  theme: "dark",
  autoStart: true,
  kiosk: true,
  noCloud: true
});
</script>
</body></html>`)
}

// ServeDoomAssets registers HTTP handlers for the embedded DOOM assets.
func ServeDoomAssets(mux *http.ServeMux) {
	sub, err := fs.Sub(doomFS, ".")
	if err != nil {
		panic(fmt.Sprintf("shadows: embedded FS missing root: %v", err))
	}
	mux.Handle("/shadows/", http.StripPrefix("/shadows/", http.FileServer(http.FS(sub))))
	mux.HandleFunc("/doom", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write(DoomPage())
	})
}

// LaunchDoom starts a local HTTP server on a random port, opens the browser
// to the DOOM page, and returns the port. Caller is responsible for shutting
// down the server when DOOM exits.
func LaunchDoom(mux *http.ServeMux) (int, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, nil, fmt.Errorf("shadows: cannot bind: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	ServeDoomAssets(mux)

	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)

	url := "http://127.0.0.1:" + strconv.Itoa(port) + "/doom"
	if err := openBrowser(url); err != nil {
		return port, func() { srv.Close() }, nil // browser open failed but server is up
	}

	return port, func() { srv.Close() }, nil
}

func openBrowser(url string) error {
	switch runtime.GOOS {
	case "linux":
		return exec.Command("xdg-open", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	case "windows":
		return exec.Command("cmd", "/c", "start", url).Start()
	default:
		return fmt.Errorf("unsupported platform")
	}
}
