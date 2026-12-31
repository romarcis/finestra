package main

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"image/png"
	"os"
	"testing"
)

// iconICO is the icon as a Windows .ico file.
func iconICO() []byte {
	sizes := []int{16, 20, 24, 32, 40, 48, 64, 128, 256}
	var dir, data bytes.Buffer
	binary.Write(&dir, binary.LittleEndian, []uint16{0, 1, uint16(len(sizes))})
	for _, s := range sizes {
		b := iconPNG(s, false)
		dir.Write([]byte{byte(s), byte(s), 0, 0, 1, 0, 32, 0}) // 256 is written 0
		binary.Write(&dir, binary.LittleEndian, []uint32{uint32(len(b)), uint32(6 + 16*len(sizes) + data.Len())})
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
	for _, size := range []int{16, 32, 256} {
		icon := iconPNG(size, false)
		if _, err := png.Decode(bytes.NewReader(icon)); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, icon) {
			t.Errorf("icona da %d non aggiornata nel programma", size)
		}
	}
}
