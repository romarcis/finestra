package main

import (
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

func init() {
	if unsafe.Sizeof(mouseInput{}) != 40 || unsafe.Sizeof(keybdInput{}) != 40 {
		panic("Finestra supporta solo Windows a 64 bit")
	}
}

func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

func regCmd(args ...string) *exec.Cmd {
	cmd := exec.Command("reg", args...)
	hideConsole(cmd)
	return cmd
}

func autostartEnabled() bool {
	return regCmd("query", runKey, "/v", "Finestra").Run() == nil
}

func setAutostart(on bool) error {
	if !on {
		regCmd("delete", runKey, "/v", "Finestra", "/f").Run()
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return regCmd("add", runKey, "/v", "Finestra", "/t", "REG_SZ", "/d", `"`+exe+`" --background`, "/f").Run()
}
