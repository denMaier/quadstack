// Quadstack manages rootless Podman Quadlets: stacks of unit files you can edit, validate,
// start and stop, with logs, image pulls and container shells. `quadstack` shows them in a
// terminal; `quadstack --webui` serves the same pages as a web UI with OIDC sign-in.
package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"time"

	"golang.org/x/term"
)

//go:embed all:web/dist
var webDist embed.FS

// version is set at build time with -ldflags "-X main.version=…"
var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	webUI := flag.Bool("webui", false, "run the web UI service instead of the terminal UI")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage:\n  quadstack          open the terminal UI as this account\n  quadstack --webui  run the web UI service\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if !*webUI {
		// Without a terminal this is most likely a service file from before --webui existed
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			log.Fatal("no terminal for the terminal UI; to run the web UI service, start quadstack with --webui")
		}
		if err := runTUI(); err != nil {
			log.Fatal(err)
		}
		return
	}
	cfg, err := LoadConfig()
	if err != nil {
		log.Fatal(err)
	}
	static, _ := fs.Sub(webDist, "web/dist")
	s := &Server{
		cfg:     cfg,
		auth:    &Authenticator{cfg: cfg},
		files:   &Files{cfg: cfg},
		systemd: &Systemd{},
		podman:  newPodman(cfg.PodmanSocket),
		static:  static,
		grants:  newGrants(cfg),
		audit:   newAudit(cfg),
	}
	if cfg.QuadletBin == "" {
		log.Print("quadlet generator not found: files are saved without validation")
	}
	log.Printf("quadstack %s listening on %s, managing %s", version, cfg.Listen, cfg.QuadletDir)
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           s.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}
