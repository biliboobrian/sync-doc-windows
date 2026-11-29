// genicon writes the application icon (PNG) used by go-winres for the .exe.
package main

import (
	"image/png"
	"log"
	"os"

	"syncdoc/windows/internal/icon"
)

func main() {
	out := "winres/icon.png"
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	f, err := os.Create(out)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, icon.Draw(256, icon.Blue, nil)); err != nil {
		log.Fatal(err)
	}
}
