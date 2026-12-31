//go:build !windows

package main

import (
	"fmt"
	"io"
	"os/exec"
	"testing"
	"time"
)

// ffmpegEncoder stands in for the Windows encoder.
type ffmpegEncoder struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out chan []byte
}

func startSlow(*testing.T) {}

func testEncoder(t *testing.T) {
	old := openEncoder
	t.Cleanup(func() { openEncoder = old })
	openEncoder = func(w, h, bps int) (videoEncoder, error) {
		e := &ffmpegEncoder{out: make(chan []byte, 64)}
		e.cmd = exec.Command("ffmpeg", "-loglevel", "error", "-f", "rawvideo", "-pix_fmt", "nv12", "-s", fmt.Sprintf("%dx%d", w, h), "-r", "30", "-i", "-",
			"-c:v", "libx264", "-profile:v", "baseline", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "1", "-flush_packets", "1", "-f", "h264", "-")
		e.in, _ = e.cmd.StdinPipe()
		r, _ := e.cmd.StdoutPipe()
		if err := e.cmd.Start(); err != nil {
			return nil, err
		}
		go func() {
			for {
				b := make([]byte, 1<<20)
				n, err := r.Read(b)
				if err != nil {
					return
				}
				e.out <- b[:n]
			}
		}()
		return e, nil
	}
}

func (e *ffmpegEncoder) Encode(p []byte, _ time.Duration, _ bool) ([][]byte, error) {
	if _, err := e.in.Write(p); err != nil {
		return nil, err
	}
	var au []byte
	wait := 300 * time.Millisecond
	for {
		select {
		case b := <-e.out:
			au, wait = append(au, b...), 8*time.Millisecond
		case <-time.After(wait):
			if au == nil {
				return nil, nil
			}
			return [][]byte{au}, nil
		}
	}
}
func (e *ffmpegEncoder) SetBitrate(int) {}
func (e *ffmpegEncoder) Name() string   { return "ffmpeg" }
func (e *ffmpegEncoder) Hardware() bool { return false }
func (e *ffmpegEncoder) Close()         { e.in.Close(); e.cmd.Process.Kill(); e.cmd.Wait() }
