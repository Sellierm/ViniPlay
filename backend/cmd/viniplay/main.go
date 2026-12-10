// Command viniplay runs the ViniPlay IPTV server.
package main

import (
	"log"

	"viniplay/internal/app"
)

func main() {
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
