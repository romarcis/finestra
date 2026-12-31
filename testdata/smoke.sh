#!/bin/bash
# Runs two real Finestra.exe on one Windows computer: pairs them, opens the
# client on the main one and takes a picture of the monitor. Git Bash.
set -eu
out=${1:-out}; mkdir -p "$out"
exe=dist/Finestra.exe
call() { # dir port path [json]
  local tok; tok=$(jq -r .ui_token "$1/config.json")
  curl -sf -H "X-Finestra-Token: $tok" ${4:+-d "$4"} "http://127.0.0.1:$2/api/$3"
}
wait_for() { # what, command
  for _ in $(seq 60); do if eval "$2"; then echo "ok: $1"; return; fi; sleep 0.5; done
  echo "NON RIUSCITO: $1"; return 1
}
FINESTRA_DIR=$(cygpath -w "$PWD/$out/main") FINESTRA_UI_PORT=24911 $exe --background & A=$!
FINESTRA_DIR=$(cygpath -w "$PWD/$out/client") FINESTRA_UI_PORT=24912 $exe --background & B=$!
finish() {
  code=$?
  powershell -NoProfile -Command "Add-Type -AssemblyName System.Windows.Forms,System.Drawing; \$b=[Windows.Forms.Screen]::PrimaryScreen.Bounds; \$i=New-Object Drawing.Bitmap \$b.Width,\$b.Height; [Drawing.Graphics]::FromImage(\$i).CopyFromScreen(0,0,0,0,\$i.Size); \$i.Save('$(cygpath -w "$PWD/$out/schermo.png")')" || true
  # In the log too, small, for whoever cannot download the artifact.
  powershell -NoProfile -Command "Add-Type -AssemblyName System.Drawing; [Drawing.Bitmap]::new('$(cygpath -w "$PWD/$out/schermo.png")').Save('$(cygpath -w "$PWD/$out/schermo.jpg")',[Drawing.Imaging.ImageFormat]::Jpeg)" || true
  echo "schermo.jpg: $(base64 -w0 "$out/schermo.jpg")" || true
  echo "--- principale"; cat "$out/main/finestra.log" || true
  echo "--- client"; cat "$out/client/finestra.log" || true
  kill $A $B 2>/dev/null || true
  exit $code
}
trap finish EXIT
M="$out/main 24911"; C="$out/client 24912"
wait_for "avvio" "call $M state >/dev/null && call $C state >/dev/null"
call $M role '{"role":"main"}' >/dev/null
call $C role '{"role":"client"}' >/dev/null
call $M stats '{"on":"1"}' >/dev/null
code=$(call $M code '{"on":"1"}' | jq -r .code)
wait_for "client pronto" "call $C state | jq -e '.state==\"ready\"' >/dev/null"
call $C connect "{\"id\":\"\",\"addr\":\"127.0.0.1\",\"code\":\"$code\"}" >/dev/null
wait_for "abbinati" "call $M state | jq -e '.peers[0].online' >/dev/null"
wait_for "visualizzatore collegato" "grep -q 'video: connected' $out/client/finestra.log"
id=$(call $M state | jq -r '.peers[0].id')
call $M open "{\"id\":\"$id\"}" >/dev/null
wait_for "video che si vede" "grep -q 'schermo mostrato' $out/main/finestra.log"
sleep 1
# Both share one monitor, so the video films itself. A red window put on top
# and then closed stays on in the video, and only there: seeing red afterwards
# means that what is on the monitor is the video.
powershell -NoProfile -Command "
Add-Type -AssemblyName System.Windows.Forms,System.Drawing
\$f=New-Object Windows.Forms.Form -Property @{TopMost=\$true;StartPosition='Manual';FormBorderStyle='None';BackColor='Red'}
\$f.SetBounds(200,450,300,200); \$f.Show()
foreach(\$i in 1..20){[Windows.Forms.Application]::DoEvents(); Start-Sleep -Milliseconds 100}
\$f.Close(); [Windows.Forms.Application]::DoEvents(); Start-Sleep -Seconds 1
\$i=New-Object Drawing.Bitmap 1,1
[Drawing.Graphics]::FromImage(\$i).CopyFromScreen(350,550,0,0,\$i.Size)
\$c=\$i.GetPixel(0,0); Write-Output \"colore: \$c\"
if(\$c.R -lt 200 -or \$c.G -gt 60){exit 1}
" && echo "ok: sul monitor c'è il video" || { echo "NON RIUSCITO: sul monitor non c'è il video"; exit 1; }
