package main

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"image"
	"image/png"
	"os"
	"reflect"
	"testing"
)

var iconSizes = []int{16, 20, 24, 32, 40, 48, 64, 128, 256}

// iconICO is the icon as a Windows .ico file.
func iconICO() []byte {
	var dir, data bytes.Buffer
	binary.Write(&dir, binary.LittleEndian, []uint16{0, 1, uint16(len(iconSizes))})
	for _, s := range iconSizes {
		b := iconPNG(s, false)
		dir.Write([]byte{byte(s), byte(s), 0, 0, 1, 0, 32, 0}) // 256 is written 0
		binary.Write(&dir, binary.LittleEndian, []uint32{uint32(len(b)), uint32(6 + 16*len(iconSizes) + data.Len())})
		data.Write(b)
	}
	return append(dir.Bytes(), data.Bytes()...)
}

// TestIcon: the icon inside Finestra.exe is the one drawn by icon.go. After
// changing it, write it again:
//
//	FINESTRA_ICO=finestra.ico go test -run TestIcon .
//	go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -ico finestra.ico -o rsrc_windows_amd64.syso
func TestIcon(t *testing.T) {
	if p := os.Getenv("FINESTRA_ICO"); p != "" {
		if err := os.WriteFile(p, iconICO(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	f, err := pe.Open("rsrc_windows_amd64.syso")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := f.Section(".rsrc").Data()
	if err != nil {
		t.Fatal(err)
	}
	// Pixels, not bytes: each version of Go compresses in its own way.
	embedded := map[int]image.Image{}
	for {
		at := bytes.Index(b, []byte("\x89PNG\r\n\x1a\n"))
		if at < 0 {
			break
		}
		img, err := png.Decode(bytes.NewReader(b[at:]))
		if err != nil {
			t.Fatal(err)
		}
		embedded[img.Bounds().Dx()] = img
		b = b[at+8:]
	}
	for _, size := range iconSizes {
		want, err := png.Decode(bytes.NewReader(iconPNG(size, false)))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(embedded[size], want) {
			t.Errorf("icona da %d non aggiornata nel programma", size)
		}
	}
}
