//go:build !cli && !browser

package main

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	nativeUser       = syscall.NewLazyDLL("user32.dll")
	nativeGDI        = syscall.NewLazyDLL("gdi32.dll")
	nativeKernel     = syscall.NewLazyDLL("kernel32.dll")
	nativeCopyMemory = nativeKernel.NewProc("RtlMoveMemory")
)

type winRect struct{ Left, Top, Right, Bottom int32 }

func nativeUTF16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func nativeCreateWindow(class, title string, style, exStyle uint32, parent, id uintptr) uintptr {
	h, _, _ := nativeUser.NewProc("CreateWindowExW").Call(uintptr(exStyle), uintptr(unsafe.Pointer(nativeUTF16(class))),
		uintptr(unsafe.Pointer(nativeUTF16(title))), uintptr(style), 0, 0, 0, 0, parent, id, 0, 0)
	return h
}

func nativeWindowText(hwnd uintptr) string {
	n, _, _ := nativeUser.NewProc("GetWindowTextLengthW").Call(hwnd)
	buf := make([]uint16, n+1)
	nativeUser.NewProc("GetWindowTextW").Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf)
}

func nativeSetText(hwnd uintptr, s string) {
	nativeUser.NewProc("SetWindowTextW").Call(hwnd, uintptr(unsafe.Pointer(nativeUTF16(s))))
}

func nativeEnable(hwnd uintptr, on bool) {
	current, _, _ := nativeUser.NewProc("IsWindowEnabled").Call(hwnd)
	if (current != 0) == on {
		return
	}
	v := uintptr(0)
	if on {
		v = 1
	}
	nativeUser.NewProc("EnableWindow").Call(hwnd, v)
}

func nativeMove(hwnd uintptr, x, y, w, h int) {
	nativeUser.NewProc("MoveWindow").Call(hwnd, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 1)
}

func nativeSend(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
	r, _, _ := nativeUser.NewProc("SendMessageW").Call(hwnd, uintptr(msg), w, l)
	return r
}

func nativeInvalidate(hwnd uintptr) {
	nativeUser.NewProc("InvalidateRect").Call(hwnd, 0, 1)
}

func nativeMessageBox(hwnd uintptr, title, message string, flags uint32) int {
	r, _, _ := nativeUser.NewProc("MessageBoxW").Call(hwnd, uintptr(unsafe.Pointer(nativeUTF16(message))), uintptr(unsafe.Pointer(nativeUTF16(title))), uintptr(flags))
	return int(r)
}

func nativeGetClientRect(hwnd uintptr) winRect {
	var rect winRect
	nativeUser.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	return rect
}

func nativeFont(points float64, dpi, weight int, family string) uintptr {
	height := -int32(points*float64(dpi)/72 + .5)
	h, _, _ := nativeGDI.NewProc("CreateFontW").Call(uintptr(height), 0, 0, 0, uintptr(weight), 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(nativeUTF16(family))))
	return h
}

func nativeDeleteObject(obj uintptr) { nativeGDI.NewProc("DeleteObject").Call(obj) }

func nativeMonitorWork(hwnd uintptr) winRect {
	monitor, _, _ := nativeUser.NewProc("MonitorFromWindow").Call(hwnd, 2)
	info := struct {
		Size          uint32
		Monitor, Work winRect
		Flags         uint32
	}{Size: 40}
	if ok, _, _ := nativeUser.NewProc("GetMonitorInfoW").Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
		return info.Work
	}
	var work winRect
	nativeUser.NewProc("SystemParametersInfoW").Call(48, 0, uintptr(unsafe.Pointer(&work)), 0)
	return work
}

func nativeAppIcon() uintptr {
	// Two offset token bars form a small, legible mark at Windows title-bar size.
	var pixels [32 * 32]uint32
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			cx, cy := max(5-x, max(x-26, 0)), max(5-y, max(y-26, 0))
			if cx*cx+cy*cy > 25 {
				continue
			}
			color := uint32(0xFF176879)
			if (x >= 8 && x <= 13 && y >= 7 && y <= 21) || (x >= 18 && x <= 23 && y >= 11 && y <= 25) {
				color = 0xFFFFFFFF
			}
			pixels[y*32+x] = color
		}
	}
	bitmap, _, _ := nativeGDI.NewProc("CreateBitmap").Call(32, 32, 1, 32, uintptr(unsafe.Pointer(&pixels)))
	var maskBits [128]byte
	mask, _, _ := nativeGDI.NewProc("CreateBitmap").Call(32, 32, 1, 1, uintptr(unsafe.Pointer(&maskBits)))
	info := struct {
		Icon        int32
		X, Y        uint32
		Mask, Color uintptr
	}{Icon: 1, Mask: mask, Color: bitmap}
	icon, _, _ := nativeUser.NewProc("CreateIconIndirect").Call(uintptr(unsafe.Pointer(&info)))
	nativeDeleteObject(bitmap)
	nativeDeleteObject(mask)
	return icon
}

type nativeWindowClass struct {
	Size, Style                                                uint32
	WndProc                                                    uintptr
	ClsExtra, WndExtra                                         int32
	Instance, Icon, Cursor, Background, Menu, Class, SmallIcon uintptr
}

type nativeMessage struct {
	Hwnd           uintptr
	Message        uint32
	Wparam, Lparam uintptr
	Time           uint32
	X, Y           int32
	Private        uint32
}

func nativeRunWindow(handler func(hwnd uintptr, msg uint32, w, l uintptr) (uintptr, bool)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if ok, _, _ := nativeUser.NewProc("SetProcessDpiAwarenessContext").Call(^uintptr(3)); ok == 0 {
		nativeUser.NewProc("SetProcessDPIAware").Call()
	}
	instance, _, _ := nativeKernel.NewProc("GetModuleHandleW").Call(0)
	cursor, _, _ := nativeUser.NewProc("LoadCursorW").Call(0, 32512)
	callback := syscall.NewCallback(func(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
		if result, handled := handler(hwnd, msg, w, l); handled {
			return result
		}
		result, _, _ := nativeUser.NewProc("DefWindowProcW").Call(hwnd, uintptr(msg), w, l)
		return result
	})
	icon := nativeAppIcon()
	if icon != 0 {
		defer nativeUser.NewProc("DestroyIcon").Call(icon)
	}
	name := nativeUTF16("TokenConsumeNativeWindow")
	class := nativeWindowClass{Size: uint32(unsafe.Sizeof(nativeWindowClass{})), WndProc: callback, Instance: instance, Cursor: cursor, Icon: icon, SmallIcon: icon, Class: uintptr(unsafe.Pointer(name))}
	if r, _, e := nativeUser.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class))); r == 0 {
		return fmt.Errorf("register window: %w", e)
	}
	var work winRect
	nativeUser.NewProc("SystemParametersInfoW").Call(48, 0, uintptr(unsafe.Pointer(&work)), 0)
	dpi, _, _ := nativeUser.NewProc("GetDpiForSystem").Call()
	if dpi == 0 {
		dpi = 96
	}
	width, height := min(1380*int(dpi)/96, int(work.Right-work.Left)), min(900*int(dpi)/96, int(work.Bottom-work.Top))
	if width <= 0 || height <= 0 {
		width, height = 1380, 900
	}
	x, y := int(work.Left)+(int(work.Right-work.Left)-width)/2, int(work.Top)+(int(work.Bottom-work.Top)-height)/2
	hwnd, _, e := nativeUser.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(nativeUTF16("Token Consume"))), 0x02cf0000,
		uintptr(x), uintptr(y), uintptr(width), uintptr(height), 0, 0, instance, 0)
	if hwnd == 0 {
		return fmt.Errorf("create window: %w", e)
	}
	nativeUser.NewProc("ShowWindow").Call(hwnd, 5)
	nativeUser.NewProc("UpdateWindow").Call(hwnd)
	var m nativeMessage
	for {
		r, _, e := nativeUser.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) == -1 {
			return fmt.Errorf("message loop: %w", e)
		}
		if r == 0 {
			return nil
		}
		if consumed, _, _ := nativeUser.NewProc("IsDialogMessageW").Call(hwnd, uintptr(unsafe.Pointer(&m))); consumed != 0 {
			continue
		}
		nativeUser.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&m)))
		nativeUser.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&m)))
	}
}
