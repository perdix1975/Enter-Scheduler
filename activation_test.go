//go:build windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func testWindowProc(hwnd uintptr, msg uint32, wparam, lparam uintptr) uintptr {
	if msg == WM_DESTROY {
		pPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, uintptr(msg), wparam, lparam)
	return r
}

// Separate process with its own real Windows GUI input queue.
func TestActivationHelperWindow(t *testing.T) {
	if os.Getenv("ENTER_ACTIVATION_HELPER") != "1" {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	inst, _, _ := pGetModuleHandleW.Call(0)
	class := utf16Ptr("EnterSchedulerNativeFocusTest")
	wc := WNDCLASSEX{CbSize: uint32(unsafe.Sizeof(WNDCLASSEX{})),
		LpfnWndProc: syscall.NewCallback(testWindowProc), HInstance: inst, LpszClassName: class,
		HbrBackground: COLOR_WINDOW + 1}
	if ok, _, _ := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		t.Fatal("RegisterClassEx failed")
	}
	hwnd, _, _ := pCreateWindowExW.Call(WS_EX_APPWINDOW,
		uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(utf16Ptr("Enter Scheduler test window"))),
		WS_OVERLAPPED|WS_CAPTION|WS_SYSMENU|WS_MINIMIZEBOX, 150, 150, 320, 120, 0, 0, inst, 0)
	if hwnd == 0 {
		t.Fatal("CreateWindowEx failed")
	}
	pShowWindow.Call(hwnd, SW_SHOW)
	pUpdateWindow.Call(hwnd)
	fmt.Printf("TEST_HWND=%d\n", hwnd)
	var msg MSG
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func startFocusHelper(t *testing.T) WindowItem {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestActivationHelperWindow$")
	cmd.Env = append(os.Environ(), "ENTER_ACTIVATION_HELPER=1")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	ch := make(chan uintptr, 1)
	go func() {
		scan := bufio.NewScanner(pipe)
		for scan.Scan() {
			if strings.HasPrefix(scan.Text(), "TEST_HWND=") {
				n, _ := strconv.ParseUint(strings.TrimPrefix(scan.Text(), "TEST_HWND="), 10, 64)
				ch <- uintptr(n)
				return
			}
		}
		ch <- 0
	}()
	select {
	case hwnd := <-ch:
		thread, pid := windowIdentity(hwnd)
		if hwnd == 0 || thread == 0 || pid == 0 {
			t.Fatal("helper failed to create a responsive window")
		}
		return WindowItem{hwnd: hwnd, thread: thread, pid: pid, title: "Test"}
	case <-time.After(5*time.Second):
		t.Fatal("timed out launching helper")
	}
	return WindowItem{}
}

func TestActivationAcrossProcesses(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// Explicitly establish an input queue for the activation thread.
	pPeekMessage := user32.NewProc("PeekMessageW")
	var msg MSG
	pPeekMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 0)

	one := startFocusHelper(t)
	two := startFocusHelper(t)
	if one.pid == two.pid {
		t.Fatal("test requires distinct processes")
	}
	if fg, _, _ := pGetForegroundWindow.Call(); fg == 0 {
		t.Skip("no interactive foreground desktop; native activation not verified")
	}
	if !activateTarget(one) || !targetForeground(one) {
		t.Fatal("could not bring first helper to actual foreground")
	}
	if !activateTarget(two) || !targetForeground(two) || targetForeground(one) {
		t.Fatal("could not switch foreground to second helper")
	}
	pShowWindowAsync.Call(one.hwnd, SW_MINIMIZE)
	deadline := time.Now().Add(time.Second)
	for {
		iconic, _, _ := pIsIconic.Call(one.hwnd)
		if iconic != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first helper did not minimize")
		}
		time.Sleep(20*time.Millisecond)
	}
	if !activateTarget(one) || !targetForeground(one) || targetForeground(two) {
		t.Fatal("could not restore and foreground minimized first helper")
	}
	wrong := one
	wrong.pid++
	if activateTarget(wrong) || targetForeground(wrong) {
		t.Fatal("mismatched target identity accepted")
	}
	postMessage := user32.NewProc("PostMessageW")
	if ok, _, _ := postMessage.Call(two.hwnd, WM_CLOSE, 0, 0); ok == 0 {
		t.Fatal("could not close second helper")
	}
	deadline = time.Now().Add(2*time.Second)
	for targetExists(two) && time.Now().Before(deadline) {
		time.Sleep(20*time.Millisecond)
	}
	if targetExists(two) || activateTarget(two) || targetForeground(two) {
		t.Fatal("closed window was accepted")
	}
	t.Log("real HWND foreground verified for two processes, minimized target, wrong identity and closed target refused")
}
