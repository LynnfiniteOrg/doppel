package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/localhttp"
)

//go:embed web/*
var assets embed.FS

func main() {
	listen := flag.String("listen", "127.0.0.1:7846", "loopback address to serve on")
	root := flag.String("root", "", "module root (default: the nearest go.mod above the working directory)")
	flag.Parse()
	if err := serve(*listen, *root); err != nil {
		fmt.Fprintln(os.Stderr, "testui:", err)
		os.Exit(1)
	}
}

func serve(listen, root string) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if !localhttp.Loopback(host) {
		return fmt.Errorf("--listen %s: only loopback addresses are allowed; the page runs commands", listen)
	}
	if root == "" {
		if root, err = moduleRoot(); err != nil {
			return err
		}
	}
	web, err := fs.Sub(assets, "web")
	if err != nil {
		return err
	}
	s := newServer(root)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return localhttp.Serve(ctx, listen,
		func(string) http.Handler { return s.routes(http.FileServerFS(web)) },
		localhttp.ServerOpts{
			ReadHeaderTimeout: 10 * time.Second,
			TrackNewConns:     true,
			OnStop: func() {
				if ctx.Err() != nil {
					fmt.Println("testui: stopping")
				}
				s.hub.Close()
				s.shutdown(15 * time.Second)
			},
		},
		func(address string) error {
			fmt.Printf("testui: %s on http://%s\n", root, address)
			return nil
		})
}

func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the working directory; pass --root")
		}
		dir = parent
	}
}
