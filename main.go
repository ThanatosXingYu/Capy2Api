package main

import (
	"embed"
	"fmt"
	"log"
	"os"

	"capy2api/internal/app"
)

//go:embed all:frontend/dist
var frontendAssets embed.FS

var version = "dev"

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "-version") {
		fmt.Println(version)
		return
	}
	if err := app.Run(frontendAssets, version); err != nil {
		log.Fatal(err)
	}
}
