# Finestra

Use your other computers from this one: move the pointer past the edge of the
screen and the computer next to it opens full screen on this monitor, used with
this mouse and keyboard. Come back past the opposite edge.

Finestra grew out of [Ponte](https://github.com/romarcis/ponte), which shares
mouse and keyboard but leaves each computer on its own monitor.

The app's interface is in Italian; the labels below are quoted as they appear.

**This is a prototype**: Windows only, on one local network.

## How to use it

1. Start `Finestra.exe` on every computer. On the one with the mouse, keyboard
   and monitor choose **PC principale**, on the others **PC da controllare**.
2. On the main computer press **Crea codice**; on the other pick the main
   computer (or type its address) and enter the code. A code is good for one
   computer and five minutes; afterwards the two reconnect on their own.
3. On the main computer drag the others around it on the map.
4. Move the pointer past that edge.

**Ctrl + Alt + Esc** always comes back; **Scroll Lock** goes to the next
computer. Whoever sits at a controlled computer sees a banner, and takes it
back by moving its mouse.

Text and files copied on one computer can be pasted on the other (files with
Ctrl+V, up to 200 MiB at a time). Between two controlled computers they do not
pass yet.

The main computer listens on TCP 24810: allow Finestra on **private networks**
when Windows asks. The program is not signed, so Windows may show "Windows
protected your PC": *More info* → *Run anyway*.

Do not use it together with Ponte on the same computer: both would react to
the screen edges.

## Updates

Finestra checks this repository's releases every few hours; *Impostazioni* →
**Cerca aggiornamenti** does it at once. **Aggiorna e riavvia** downloads the new
`Finestra.exe`, compares it with the SHA-256 digest GitHub publishes, and
restarts. The release needs a tag like `v0.1.2`, a file named `Finestra.exe`,
and must not be marked as a pre-release.

To publish one: *Actions* → **Pubblica release** → *Run workflow*, with the version.

## Current limits

- The lock screen, administrator prompts and programs run as administrator are
  not controlled (the last ones are if Finestra itself runs as administrator).
- One monitor per computer: the main one.
- No sound, no images on the clipboard, no Linux, no connection between
  different networks.
- Screens larger than 2560×1600 are sent at half resolution.

## Security

The connection is encrypted (X25519 + AES-GCM; the video DTLS-SRTP, with keys
checked over that connection). The code is used in a password-authenticated key
exchange (CPace): someone in the middle gets one guess per attempt and cannot
try codes offline. After five wrong tries the code is cancelled.

## Building and testing

Needs Go; no C compiler.

```sh
./build.sh        # dist/Finestra.exe
go test ./...
FINESTRA_BROWSER=/path/to/chromium go test -run TestViewer -v .   # the whole video path; needs node, playwright and, on Linux, ffmpeg
```

`FINESTRA_CAPTURE=gdi` and `FINESTRA_ENCODER=software` force the fallbacks.
`FINESTRA_DIR` and `FINESTRA_UI_PORT` allow a second Finestra on one computer.

## How it is built

| File | What it holds |
|---|---|
| `node.go` | connections, switching at screen edges, replaying input, pasting |
| `stream.go` | on the client: WebRTC and the capture → encode → send loop |
| `capture_windows.go` | the screen, with DXGI desktop duplication or GDI |
| `encode_windows.go`, `com_windows.go` | H.264 with Media Foundation, graphics card first |
| `nv12.go` | colors for the encoder |
| `view.go`, `web/view.html` | the viewer, a WebView2 page over the whole monitor |
| `crypto.go`, `proto.go` | encrypted connection and messages |
| `layout.go` | the screen map |
| `update.go` | updates from the GitHub releases |
| `clip*.go`, `files.go` | copied text and files |
| `input_windows.go` | low-level hooks and `SendInput` |
| `gui_windows.go`, `ui.go`, `web/index.html` | window, notification area icon, page and its API |

Ports: TCP 24810 (connection), UDP 24812 (discovery), TCP 24811 local only (window).
