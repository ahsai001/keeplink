//go:build windows

package main

import (
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"keeplink/internal/client"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")

	pGetModuleHandleW   = kernel32.NewProc("GetModuleHandleW")
	pRegisterClassExW   = user32.NewProc("RegisterClassExW")
	pCreateWindowExW    = user32.NewProc("CreateWindowExW")
	pDefWindowProcW     = user32.NewProc("DefWindowProcW")
	pDestroyWindow      = user32.NewProc("DestroyWindow")
	pPostQuitMessage    = user32.NewProc("PostQuitMessage")
	pGetMessageW        = user32.NewProc("GetMessageW")
	pTranslateMessage   = user32.NewProc("TranslateMessage")
	pDispatchMessageW   = user32.NewProc("DispatchMessageW")
	pLoadIconW          = user32.NewProc("LoadIconW")
	pCreatePopupMenu    = user32.NewProc("CreatePopupMenu")
	pAppendMenuW        = user32.NewProc("AppendMenuW")
	pTrackPopupMenu     = user32.NewProc("TrackPopupMenu")
	pDestroyMenu        = user32.NewProc("DestroyMenu")
	pSetForegroundWin   = user32.NewProc("SetForegroundWindow")
	pGetCursorPos       = user32.NewProc("GetCursorPos")
	pShellNotifyIconW   = shell32.NewProc("Shell_NotifyIconW")
	pShellExecuteW      = shell32.NewProc("ShellExecuteW")
)

const (
	wmDestroy     = 0x0002
	wmCommand     = 0x0111
	wmTrayIcon    = 0x0400 + 1
	wmRButtonUp   = 0x0205
	wmLButtonDbl  = 0x0203
	nimAdd        = 0x00000000
	nimModify     = 0x00000001
	nimDelete     = 0x00000002
	nifMessage    = 0x00000001
	nifIcon       = 0x00000002
	nifTip        = 0x00000004
	idiApp        = 32512
	mfString      = 0x00000000
	mfSeparator   = 0x00000800
	tpmBottomAlign = 0x0020
	tpmLeftAlign   = 0x0000

	cmdOpenStatus  = 1001
	cmdForceReconn = 1002
	cmdExit        = 1003
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type point struct{ X, Y int32 }

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type notifyIconDataW struct {
	Size            uint32
	Hwnd            uintptr
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            uintptr
	Tip             [128]uint16
}

func runTray(cli *client.Client, doneCh <-chan struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInst, _, _ := pGetModuleHandleW.Call(0)
	hIcon, _, _ := pLoadIconW.Call(0, uintptr(idiApp))
	clsName, _ := syscall.UTF16PtrFromString("KeepLinkTray")

	var hwnd uintptr
	wndProc := syscall.NewCallback(func(h uintptr, m uint32, wp, lp uintptr) uintptr {
		switch m {
		case wmTrayIcon:
			switch lp {
			case wmLButtonDbl:
				openStatusURL(cli)
			case wmRButtonUp:
				showTrayMenu(h, cli)
			}
			return 0
		case wmCommand:
			switch wp & 0xffff {
			case cmdOpenStatus:
				openStatusURL(cli)
			case cmdForceReconn:
				cli.ForceDropTunnels()
			case cmdExit:
				pDestroyWindow.Call(h)
			}
			return 0
		case wmDestroy:
			pPostQuitMessage.Call(0)
			return 0
		}
		ret, _, _ := pDefWindowProcW.Call(h, uintptr(m), wp, lp)
		return ret
	})

	wc := wndClassExW{
		Size:      uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:   wndProc,
		Instance:  hInst,
		ClassName: clsName,
	}
	pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	hwnd, _, _ = pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(clsName)), uintptr(unsafe.Pointer(clsName)),
		0, 0, 0, 0, 0, 0, 0, hInst, 0)

	nid := notifyIconDataW{
		Size:            uint32(unsafe.Sizeof(notifyIconDataW{})),
		Hwnd:            hwnd,
		ID:              1,
		Flags:           nifMessage | nifIcon | nifTip,
		CallbackMessage: wmTrayIcon,
		Icon:            hIcon,
	}
	setTip(&nid, "KeepLink: Starting...")
	pShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	defer pShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))

	stopUpdate := make(chan struct{})
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopUpdate:
				return
			case <-doneCh:
				pDestroyWindow.Call(hwnd)
				return
			case <-ticker.C:
				snap := cli.Snapshot()
				setTip(&nid, fmt.Sprintf("KeepLink: %s", snap.Status))
				nid.Flags = nifTip
				pShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
			}
		}
	}()

	var m msg
	for {
		ret, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	close(stopUpdate)
}

func setTip(nid *notifyIconDataW, text string) {
	u16, _ := syscall.UTF16FromString(text)
	for i := range nid.Tip {
		nid.Tip[i] = 0
	}
	copy(nid.Tip[:len(nid.Tip)-1], u16)
}

func openStatusURL(cli *client.Client) {
	snap := cli.Snapshot()
	urlStr := "http://" + snap.RelayAddr
	if snap.Listen != "" {
		urlStr = "http://127.0.0.1:19434"
	}
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString(urlStr)
	pShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
}

func showTrayMenu(hwnd uintptr, _ *client.Client) {
	hMenu, _, _ := pCreatePopupMenu.Call()
	defer pDestroyMenu.Call(hMenu)

	s1, _ := syscall.UTF16PtrFromString("Open Status Dashboard")
	s2, _ := syscall.UTF16PtrFromString("Force Reconnect Tunnel")
	s3, _ := syscall.UTF16PtrFromString("Exit")

	pAppendMenuW.Call(hMenu, mfString, cmdOpenStatus, uintptr(unsafe.Pointer(s1)))
	pAppendMenuW.Call(hMenu, mfString, cmdForceReconn, uintptr(unsafe.Pointer(s2)))
	pAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	pAppendMenuW.Call(hMenu, mfString, cmdExit, uintptr(unsafe.Pointer(s3)))

	var pt point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	pSetForegroundWin.Call(hwnd)
	pTrackPopupMenu.Call(hMenu, tpmBottomAlign|tpmLeftAlign, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
}
