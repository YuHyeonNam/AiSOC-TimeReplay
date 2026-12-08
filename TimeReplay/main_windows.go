//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

func uintptrFrom(p *uint16) uintptr { return uintptr(unsafe.Pointer(p)) }

func run() error {
	local, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	state := filepath.Join(local, "TimeReplay")
	// Save mutable data per-user, outside the downloaded executable directory.
	if err = os.MkdirAll(state, 0700); err != nil {
		return err
	}

	lockName, _ := syscall.UTF16PtrFromString("Local\\TimeReplayDesktop")
	handle, _, lockErr := syscall.NewLazyDLL("kernel32.dll").NewProc("CreateMutexW").Call(0, 0, uintptrFrom(lockName))
	if handle == 0 {
		return lockErr
	}
	defer syscall.CloseHandle(syscall.Handle(handle))
	if lockErr == syscall.Errno(183) {
		return fmt.Errorf("Time Replay is already running")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	a, err := newApp(state, "timereplay.invalid", filepath.Join(filepath.Dir(exe), "scenario", "scenario.json"))
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err = runWindow(a)
	a.Lock()
	resetDone := a.resetting
	done := a.done
	if a.cancel != nil {
		a.cancel()
	}
	a.Unlock()
	if resetDone != nil {
		<-resetDone
	}
	if done != nil {
		<-done
	}
	return err
}

func main() {
	if len(os.Args) == 4 && os.Args[1] == "--inspect" {
		d, e := loadDataset(os.Args[2])
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			os.Exit(1)
		}
		out, e := os.Create(os.Args[3])
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			os.Exit(1)
		}
		defer out.Close()
		ids := make([]string, 0, len(d.Events))
		for _, v := range d.Events {
			ids = append(ids, v.ID)
		}
		if e = json.NewEncoder(out).Encode(Fields{"catalog": d.catalog(), "ids": ids}); e != nil {
			fmt.Fprintln(os.Stderr, e)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		title, _ := syscall.UTF16PtrFromString("Time Replay")
		msg, _ := syscall.UTF16PtrFromString(err.Error())
		syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptrFrom(msg), uintptrFrom(title), 16)
	}
}
