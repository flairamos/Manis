//go:build windows

package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procSetWindowLongPtrW   = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW     = user32.NewProc("CallWindowProcW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procIsIconic            = user32.NewProc("IsIconic")
	procFindWindowW         = user32.NewProc("FindWindowW")
	procShellExecuteW       = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteW")
)

const (
	gwlWndProc = ^uintptr(3) // -4
	wmClose    = 0x0010
	swHide     = 0
	swShow     = 5
	swRestore  = 9
)

type webviewWindow struct {
	wv       webview2.WebView
	hwnd     uintptr
	oldProc  uintptr
	callback uintptr
}

func createDesktopWindow(url string) (desktopWindow, error) {
	cfgDir, err := os.UserCacheDir()
	if err != nil || cfgDir == "" {
		cfgDir = filepath.Join(os.TempDir(), "Manis")
	}
	wv := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  filepath.Join(cfgDir, "Manis", "WebView2"),
		WindowOptions: webview2.WindowOptions{
			Title:  "Manis",
			Width:  1280,
			Height: 840,
			Center: true,
		},
	})
	if wv == nil {
		return nil, errors.New("WebView2 运行时不可用，请安装 Microsoft Edge WebView2 Runtime")
	}
	w := &webviewWindow{wv: wv, hwnd: uintptr(wv.Window())}
	// Closing the window hides it to the tray; use the tray to really quit.
	cb := syscall.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
		if msg == wmClose {
			procShowWindow.Call(hwnd, swHide)
			return 0
		}
		r, _, _ := procCallWindowProcW.Call(w.oldProc, hwnd, msg, wp, lp)
		return r
	})
	old, _, _ := procSetWindowLongPtrW.Call(w.hwnd, gwlWndProc, cb)
	w.oldProc = old
	w.callback = cb
	wv.Navigate(url)
	return w, nil
}

func (w *webviewWindow) Run() { w.wv.Run() }

func (w *webviewWindow) Show() {
	if w.hwnd == 0 {
		return
	}
	if r, _, _ := procIsIconic.Call(w.hwnd); r != 0 {
		procShowWindow.Call(w.hwnd, swRestore)
	} else {
		procShowWindow.Call(w.hwnd, swShow)
	}
	procSetForegroundWindow.Call(w.hwnd)
}

func (w *webviewWindow) Hide() {
	if w.hwnd != 0 {
		procShowWindow.Call(w.hwnd, swHide)
	}
}

func (w *webviewWindow) Eval(js string) { w.wv.Eval(js) }

func (w *webviewWindow) Terminate() {
	w.wv.Dispatch(func() { w.wv.Terminate() })
}

func openExternalBrowser(url string) {
	verb, _ := windows.UTF16PtrFromString("open")
	u, _ := windows.UTF16PtrFromString(url)
	procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(u)), 0, 0, 1)
}

// focusExistingWindow brings an already running Manis window to the front.
func focusExistingWindow() {
	class, _ := windows.UTF16PtrFromString("webview")
	title, _ := windows.UTF16PtrFromString("Manis")
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)))
	if hwnd == 0 {
		hwnd, _, _ = procFindWindowW.Call(0, uintptr(unsafe.Pointer(title)))
	}
	if hwnd == 0 {
		return
	}
	if r, _, _ := procIsIconic.Call(hwnd); r != 0 {
		procShowWindow.Call(hwnd, swRestore)
	} else {
		procShowWindow.Call(hwnd, swShow)
	}
	procSetForegroundWindow.Call(hwnd)
}
