package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

func main() {
	raw := flag.String("url", "http://127.0.0.1:7745", "HTTP loopback address of the outer daemon")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "Unexpected arguments; use mobius-desktop --help.")
		os.Exit(2)
	}
	target, err := daemonURL(*raw)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	err = wails.Run(&options.App{Title: "mobius", Width: 1280, Height: 800, BackgroundColour: &options.RGBA{R: 10, G: 11, B: 14, A: 255}, AssetServer: &assetserver.Options{Handler: newProxy(target, os.Getenv("MOBIUS_API_TOKEN"))}})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Could not open the mobius window:", err)
		os.Exit(1)
	}
}
