//go:build windows

package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/getlantern/systray"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/sys/windows"
)

// -----------------------------------------------------------------------------
// DPI awareness
// -----------------------------------------------------------------------------

var (
	user32                     = windows.NewLazySystemDLL("user32.dll")
	shcore                     = windows.NewLazySystemDLL("Shcore.dll")
	procSetProcessDpiAwareness = shcore.NewProc("SetProcessDpiAwareness")
	procSetProcessDPIAware     = user32.NewProc("SetProcessDPIAware")
)

// PROCESS_DPI_AWARENESS
const (
	PROCESS_DPI_UNAWARE           = 0
	PROCESS_SYSTEM_DPI_AWARE      = 1
	PROCESS_PER_MONITOR_DPI_AWARE = 2
)

func enableDPIAwareness() {
	// Preferred: Shcore.SetProcessDpiAwareness (Win 8.1+)
	if procSetProcessDpiAwareness.Find() == nil {
		r1, _, err := procSetProcessDpiAwareness.Call(uintptr(PROCESS_PER_MONITOR_DPI_AWARE))
		if r1 == 0 { // S_OK
			log.Println("DPI awareness: per-monitor (Shcore)")
			return
		}
		log.Println("SetProcessDpiAwareness failed:", err)
	}

	// Fallback: user32.SetProcessDPIAware (Vista+)
	if procSetProcessDPIAware.Find() == nil {
		r1, _, err := procSetProcessDPIAware.Call()
		if r1 != 0 {
			log.Println("DPI awareness: system (SetProcessDPIAware)")
			return
		}
		log.Println("SetProcessDPIAware failed:", err)
	}
}

// -----------------------------------------------------------------------------
// VirtualDesktopAccessor.dll bindings
// -----------------------------------------------------------------------------

// VirtualDesktopAccessor.dll should be next to the EXE
var vdaDLL = windows.NewLazyDLL("VirtualDesktopAccessor.dll")

var (
	procGetCurrentDesktopNumber   = vdaDLL.NewProc("GetCurrentDesktopNumber")
	procGoToDesktopNumber         = vdaDLL.NewProc("GoToDesktopNumber")
	procMoveWindowToDesktopNumber = vdaDLL.NewProc("MoveWindowToDesktopNumber")
	procIsWindowOnDesktopNumber   = vdaDLL.NewProc("IsWindowOnDesktopNumber")
)

func getCurrentDesktopNumber() (int32, error) {
	if err := vdaDLL.Load(); err != nil {
		return -1, fmt.Errorf("failed to load VirtualDesktopAccessor.dll: %w", err)
	}
	r1, _, _ := procGetCurrentDesktopNumber.Call()
	n := int32(r1)
	if n < 0 {
		return -1, fmt.Errorf("GetCurrentDesktopNumber returned %d", n)
	}
	return n, nil
}

func goToDesktop(idx int32) error {
	if err := vdaDLL.Load(); err != nil {
		return fmt.Errorf("load VDA: %w", err)
	}
	r1, _, err := procGoToDesktopNumber.Call(uintptr(idx))
	if r1 == 0 {
		return fmt.Errorf("GoToDesktopNumber failed: %v", err)
	}
	return nil
}

func moveForegroundWindowToDesktop(idx int32) error {
	if err := vdaDLL.Load(); err != nil {
		return fmt.Errorf("load VDA: %w", err)
	}
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return fmt.Errorf("no foreground window")
	}
	r1, _, err := procMoveWindowToDesktopNumber.Call(hwnd, uintptr(idx))
	if r1 == 0 {
		return fmt.Errorf("MoveWindowToDesktopNumber failed: %v", err)
	}
	return nil
}

func isWindowOnDesktop(hwnd uintptr, desktopIdx int32) bool {
	if err := vdaDLL.Load(); err != nil {
		// if VDA can’t load, don’t filter by desktop
		return true
	}
	if err := procIsWindowOnDesktopNumber.Find(); err != nil {
		// function not present in this VDA build – don’t filter
		return true
	}
	r1, _, _ := procIsWindowOnDesktopNumber.Call(hwnd, uintptr(desktopIdx))
	return r1 != 0
}

// -----------------------------------------------------------------------------
// Icon font + dynamic number icon
// -----------------------------------------------------------------------------

var iconFace font.Face

func loadIconFont() {
	if iconFace != nil {
		return
	}

	// Try Segoe UI from Windows fonts
	const fontPath = `C:\Windows\Fonts\segoeui.ttf`
	data, err := os.ReadFile(fontPath)
	if err != nil {
		log.Println("failed to read font, using basicfont:", err)
		iconFace = basicfont.Face7x13
		return
	}

	fnt, err := opentype.Parse(data)
	if err != nil {
		log.Println("failed to parse font, using basicfont:", err)
		iconFace = basicfont.Face7x13
		return
	}

	face, err := opentype.NewFace(fnt, &opentype.FaceOptions{
		Size:    20, // good for 32x32
		DPI:     96,
		Hinting: font.HintingFull,
	})
	if err != nil {
		log.Println("failed to create face, using basicfont:", err)
		iconFace = basicfont.Face7x13
		return
	}

	iconFace = face
}

func makeNumberIcon(num int) []byte {
	loadIconFont()

	const iconSize = 32
	const padX = 4 // horizontal transparent margin
	const padY = 4 // vertical transparent margin

	img := image.NewRGBA(image.Rect(0, 0, iconSize, iconSize))

	// Fully transparent background
	draw.Draw(img, img.Bounds(), &image.Uniform{color.RGBA{0, 0, 0, 0}}, image.Point{}, draw.Src)

	label := fmt.Sprintf("%d", num)

	shadow := color.RGBA{0, 0, 0, 160}
	white := color.RGBA{255, 255, 255, 255}

	d := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(white),
		Face: iconFace,
	}

	bounds, _ := d.BoundString(label)
	textWidth := (bounds.Max.X - bounds.Min.X).Ceil()
	textHeight := (bounds.Max.Y - bounds.Min.Y).Ceil()

	contentW := iconSize - 2*padX
	contentH := iconSize - 2*padY

	x := padX + (contentW-textWidth)/2
	y := padY + (contentH-textHeight)/2 - bounds.Min.Y.Ceil()

	// small tweak so it sits a bit higher (matches battery better)
	y -= -2

	// Shadow
	dShadow := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(shadow),
		Face: iconFace,
		Dot:  fixed.P(x+1, y+1),
	}
	dShadow.DrawString(label)

	// Main text (draw twice for fake bold)
	d.Dot = fixed.P(x, y)
	d.DrawString(label)
	d.Dot = fixed.P(x, y-1)
	d.DrawString(label)

	// Encode PNG -> ICO (unchanged)
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		return nil
	}
	pngData := pngBuf.Bytes()

	ico := &bytes.Buffer{}
	ico.Write([]byte{0x00, 0x00})
	ico.Write([]byte{0x01, 0x00})
	ico.Write([]byte{0x01, 0x00})
	ico.Write([]byte{iconSize, iconSize})
	ico.Write([]byte{0x00, 0x00})
	ico.Write([]byte{0x01, 0x00})
	ico.Write([]byte{0x20, 0x00})

	bytesInRes := uint32(len(pngData))
	ico.Write([]byte{
		byte(bytesInRes),
		byte(bytesInRes >> 8),
		byte(bytesInRes >> 16),
		byte(bytesInRes >> 24),
	})

	imageOffset := uint32(6 + 16)
	ico.Write([]byte{
		byte(imageOffset),
		byte(imageOffset >> 8),
		byte(imageOffset >> 16),
		byte(imageOffset >> 24),
	})

	ico.Write(pngData)
	return ico.Bytes()
}

// -----------------------------------------------------------------------------
// WinAPI: hotkeys, tiling helpers
// -----------------------------------------------------------------------------

var (
	procRegisterHotKey      = user32.NewProc("RegisterHotKey")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procGetForegroundWindow = user32.NewProc("GetForegroundWindow")
	procEnumWindows         = user32.NewProc("EnumWindows")
	procIsWindowVisible     = user32.NewProc("IsWindowVisible")
	procIsIconic            = user32.NewProc("IsIconic")
	procIsWindowEnabled     = user32.NewProc("IsWindowEnabled")
	procGetWindow           = user32.NewProc("GetWindow")
	procGetClassNameW       = user32.NewProc("GetClassNameW")
	procGetWindowRect       = user32.NewProc("GetWindowRect")
	procMonitorFromWindow   = user32.NewProc("MonitorFromWindow")
	procMonitorFromRect     = user32.NewProc("MonitorFromRect")
	procGetMonitorInfoW     = user32.NewProc("GetMonitorInfoW")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procSetWindowPos        = user32.NewProc("SetWindowPos")
	procIsZoomed            = user32.NewProc("IsZoomed")
	procShowWindow          = user32.NewProc("ShowWindow")
)

// messages / modifiers
const (
	WM_HOTKEY = 0x0312

	MOD_ALT   = 0x0001
	MOD_SHIFT = 0x0004

	GW_OWNER = 4

	MONITOR_DEFAULTTONULL    = 0
	MONITOR_DEFAULTTOPRIMARY = 1
	MONITOR_DEFAULTTONEAREST = 2

	SW_RESTORE         = 9
	SWP_NOZORDER       = 0x0004
	SWP_NOOWNERZORDER  = 0x0200
	SWP_NOACTIVATE     = 0x0010
	SWP_ASYNCWINDOWPOS = 0x4000
)

// hotkey IDs
const (
	HOTKEY_SWITCH_BASE = 1   // 1..9: Alt+1..9
	HOTKEY_MOVE_BASE   = 101 // 101..109: Alt+Shift+1..9
	HOTKEY_TILE        = 204 // Alt+D
	HOTKEY_LAYOUT      = 205 // Alt+L
)

type POINT struct {
	X, Y int32
}

type MSG struct {
	Hwnd    windows.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      POINT
}

type RECT struct {
	Left, Top, Right, Bottom int32
}

type MONITORINFO struct {
	cbSize    uint32
	rcMonitor RECT
	rcWork    RECT
	dwFlags   uint32
}

// -----------------------------------------------------------------------------
// Tiling state
// -----------------------------------------------------------------------------

type TileLayout int

const (
	LayoutMasterStack TileLayout = iota // big left, smaller stack on right
	LayoutMonocle
	LayoutCount
)

var (
	currentLayout TileLayout = LayoutMonocle
	tileMargin    int32      = 15
	tileGap       int32      = 15
	masterPercent int32      = 50 // used for MasterStack
)

var ignoredClasses = []string{
	"Progman",
	"WorkerW",
	"Shell_TrayWnd",
	"Shell_SecondaryTrayWnd",
	"Windows.UI.Core.CoreWindow",
}

// -----------------------------------------------------------------------------
// Tiling helpers
// -----------------------------------------------------------------------------

func getWindowRect(hwnd uintptr, rc *RECT) bool {
	r1, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(rc)))
	return r1 != 0
}

func getMonitorWorkArea(monitor uintptr) (RECT, bool) {
	var mi MONITORINFO
	mi.cbSize = uint32(unsafe.Sizeof(mi))
	r1, _, _ := procGetMonitorInfoW.Call(monitor, uintptr(unsafe.Pointer(&mi)))
	if r1 == 0 {
		return RECT{}, false
	}
	return mi.rcWork, true
}

func getTargetMonitor() uintptr {
	// Prefer foreground window
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd != 0 {
		m, _, _ := procMonitorFromWindow.Call(hwnd, MONITOR_DEFAULTTONEAREST)
		if m != 0 {
			return m
		}
	}
	// Fallback: cursor
	var pt POINT
	r1, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	if r1 != 0 {
		rc := RECT{Left: pt.X, Top: pt.Y, Right: pt.X + 1, Bottom: pt.Y + 1}
		m, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&rc)), MONITOR_DEFAULTTONEAREST)
		if m != 0 {
			return m
		}
	}
	return 0
}

func isTileEligible(hwnd uintptr, targetMonitor uintptr, desktopIdx int32) bool {
	if hwnd == 0 {
		return false
	}

	// visible
	r1, _, _ := procIsWindowVisible.Call(hwnd)
	if r1 == 0 {
		return false
	}
	// not minimized
	r1, _, _ = procIsIconic.Call(hwnd)
	if r1 != 0 {
		return false
	}
	// enabled
	r1, _, _ = procIsWindowEnabled.Call(hwnd)
	if r1 == 0 {
		return false
	}
	// no owner (skip tool windows etc.)
	owner, _, _ := procGetWindow.Call(hwnd, GW_OWNER)
	if owner != 0 {
		return false
	}

	// class filter
	var classBuf [64]uint16
	r1, _, _ = procGetClassNameW.Call(
		hwnd,
		uintptr(unsafe.Pointer(&classBuf[0])),
		uintptr(len(classBuf)),
	)
	if r1 != 0 {
		cls := windows.UTF16ToString(classBuf[:])
		for _, s := range ignoredClasses {
			if cls == s {
				return false
			}
		}
	}

	var rc RECT
	if !getWindowRect(hwnd, &rc) {
		return false
	}
	if rc.Right <= rc.Left || rc.Bottom <= rc.Top {
		return false
	}

	m, _, _ := procMonitorFromRect.Call(
		uintptr(unsafe.Pointer(&rc)),
		MONITOR_DEFAULTTONULL,
	)
	if m == 0 || m != targetMonitor {
		return false
	}

	// only windows on current virtual desktop
	if !isWindowOnDesktop(hwnd, desktopIdx) {
		return false
	}

	return true
}

type enumContext struct {
	monitor    uintptr
	desktopIdx int32
	windows    []uintptr
}

func collectWindowsForMonitor(monitor uintptr, desktopIdx int32) []uintptr {
	ctx := &enumContext{monitor: monitor, desktopIdx: desktopIdx}
	cb := syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
		c := (*enumContext)(unsafe.Pointer(lparam))
		if isTileEligible(hwnd, c.monitor, c.desktopIdx) {
			c.windows = append(c.windows, hwnd)
		}
		return 1 // continue
	})
	procEnumWindows.Call(cb, uintptr(unsafe.Pointer(ctx)))
	return ctx.windows
}

func placeWindow(hwnd uintptr, target RECT) {
	// restore if maximized
	r1, _, _ := procIsZoomed.Call(hwnd)
	if r1 != 0 {
		procShowWindow.Call(hwnd, SW_RESTORE)
	}

	width := target.Right - target.Left
	height := target.Bottom - target.Top

	procSetWindowPos.Call(
		hwnd,
		0,
		uintptr(int32(target.Left)),
		uintptr(int32(target.Top)),
		uintptr(int32(width)),
		uintptr(int32(height)),
		SWP_NOZORDER|SWP_NOOWNERZORDER|SWP_NOACTIVATE|SWP_ASYNCWINDOWPOS,
	)
}

// layouts

func layoutMasterStack(area RECT, n int) []RECT {
	rects := make([]RECT, n)
	if n == 0 {
		return rects
	}
	if n == 1 {
		rects[0] = area
		return rects
	}

	// Work in ints to avoid int32 * int issues
	left := int(area.Left)
	top := int(area.Top)
	right := int(area.Right)
	bottom := int(area.Bottom)

	totalW := right - left
	totalH := bottom - top
	gap := int(tileGap)
	masterPct := int(masterPercent)

	if totalW <= 0 || totalH <= 0 {
		return rects
	}

	// Master width (left side)
	masterW := (totalW - gap) * masterPct / 100
	if masterW < 1 {
		masterW = totalW / 2
	}

	// Master window fills full height on the left
	rects[0] = RECT{
		Left:   int32(left),
		Top:    int32(top),
		Right:  int32(left + masterW),
		Bottom: int32(bottom),
	}

	// Stack on the right
	stackLeft := left + masterW + gap
	stackW := right - stackLeft
	if stackW < 0 {
		stackW = 0
	}

	stackCount := n - 1
	if stackCount <= 0 {
		stackCount = 1
	}

	// Vertical stacking with gaps between stack windows
	totalStackH := totalH - gap*(stackCount-1)
	if totalStackH < 0 {
		totalStackH = 0
	}
	cellH := totalStackH / stackCount
	y := top

	for i := 1; i < n; i++ {
		bottomY := y + cellH
		if i == n-1 {
			// last one eats any leftover pixels
			bottomY = top + totalH
		}
		rects[i] = RECT{
			Left:   int32(stackLeft),
			Top:    int32(y),
			Right:  int32(stackLeft + stackW),
			Bottom: int32(bottomY),
		}
		y = bottomY + gap
	}

	return rects
}

func layoutMonocle(area RECT, n int) []RECT {
	rects := make([]RECT, n)
	for i := 0; i < n; i++ {
		rects[i] = area
	}
	return rects
}

func tileWindows() {
	deskIdx, err := getCurrentDesktopNumber()
	if err != nil {
		log.Println("tile: GetCurrentDesktopNumber failed:", err)
		return
	}

	monitor := getTargetMonitor()
	if monitor == 0 {
		log.Println("tile: no target monitor")
		return
	}

	work, ok := getMonitorWorkArea(monitor)
	if !ok {
		log.Println("tile: GetMonitorInfo failed")
		return
	}

	// apply margin
	work.Left += tileMargin
	work.Top += tileMargin
	work.Right -= tileMargin
	work.Bottom -= tileMargin
	if work.Right <= work.Left || work.Bottom <= work.Top {
		return
	}

	wins := collectWindowsForMonitor(monitor, deskIdx)
	if len(wins) == 0 {
		return
	}

	var rects []RECT
	switch currentLayout {
	case LayoutMasterStack:
		rects = layoutMasterStack(work, len(wins))
	case LayoutMonocle:
		rects = layoutMonocle(work, len(wins))
	default:
		rects = layoutMonocle(work, len(wins))
	}

	for i, hwnd := range wins {
		placeWindow(hwnd, rects[i])
	}
}

func cycleLayout() {
	currentLayout++
	if currentLayout >= LayoutCount {
		currentLayout = 0
	}
	tileWindows()
}

// -----------------------------------------------------------------------------
// Hotkeys
// -----------------------------------------------------------------------------

func registerHotKey(id int, mods uint, vk uint) error {
	r1, _, err := procRegisterHotKey.Call(
		0, // thread-level
		uintptr(id),
		uintptr(mods),
		uintptr(vk),
	)
	if r1 == 0 {
		return fmt.Errorf("RegisterHotKey id=%d failed: %v", id, err)
	}
	return nil
}

func handleHotkey(id int) {
	switch {
	// Alt+1..9 → switch desktop
	case id >= HOTKEY_SWITCH_BASE && id < HOTKEY_SWITCH_BASE+9:
		idx := int32(id - HOTKEY_SWITCH_BASE) // 0-based
		if err := goToDesktop(idx); err != nil {
			log.Println("goToDesktop:", err)
		}
	// Alt+Shift+1..9 → move window + follow
	case id >= HOTKEY_MOVE_BASE && id < HOTKEY_MOVE_BASE+9:
		idx := int32(id - HOTKEY_MOVE_BASE)
		if err := moveForegroundWindowToDesktop(idx); err != nil {
			log.Println("moveForegroundWindowToDesktop:", err)
			return
		}
		if err := goToDesktop(idx); err != nil {
			log.Println("goToDesktop after move:", err)
		}
	case id == HOTKEY_TILE:
		tileWindows()
	case id == HOTKEY_LAYOUT:
		cycleLayout()
	}
}

func hotkeyLoop() {
	runtime.LockOSThread()

	// Alt+1..9  → switch desktop
	for i := 1; i <= 9; i++ {
		id := HOTKEY_SWITCH_BASE + i - 1
		vk := uint('0' + i)
		if err := registerHotKey(id, MOD_ALT, vk); err != nil {
			log.Println("registerHotKey Alt+", i, ":", err)
		}
	}

	// Alt+Shift+1..9 → move window
	for i := 1; i <= 9; i++ {
		id := HOTKEY_MOVE_BASE + i - 1
		vk := uint('0' + i)
		if err := registerHotKey(id, MOD_ALT|MOD_SHIFT, vk); err != nil {
			log.Println("registerHotKey Alt+Shift+", i, ":", err)
		}
	}

	// Alt+D, Alt+L
	// _ = registerHotKey(HOTKEY_TILE, MOD_ALT, 'D')
	// _ = registerHotKey(HOTKEY_LAYOUT, MOD_ALT, 'L')

	var msg MSG
	for {
		r1, _, err := procGetMessageW.Call(
			uintptr(unsafe.Pointer(&msg)),
			0,
			0,
			0,
		)
		if int32(r1) <= 0 {
			if err != nil && err.Error() != "The operation completed successfully." {
				log.Println("GetMessageW:", err)
			}
			break
		}
		if msg.Message == WM_HOTKEY {
			handleHotkey(int(msg.WParam))
		}
	}
}

// -----------------------------------------------------------------------------
// Tray app
// -----------------------------------------------------------------------------

func main() {
	enableDPIAwareness()
	loadIconFont()

	// for debugging, run once without -H=windowsgui to see logs on console
	go hotkeyLoop()

	systray.Run(onReady, onExit)
}

func onReady() {
	systray.SetIcon(makeNumberIcon(1))
	systray.SetTooltip("Virtual Desktop: starting...")

	desktopItem := systray.AddMenuItem("Desktop ?", "Current virtual desktop")
	mQuit := systray.AddMenuItem("Quit", "Quit the app")

	// Quit handler
	go func() {
		<-mQuit.ClickedCh
		systray.Quit()
	}()

	// Poll virtual desktop number
	go func() {
		var last int32 = -1
		for {
			n, err := getCurrentDesktopNumber()
			if err != nil {
				log.Println("getCurrentDesktopNumber error:", err)
				desktopItem.SetTitle("Error reading desktop")
				systray.SetTooltip("Error reading current virtual desktop")
				time.Sleep(3 * time.Second)
				continue
			}

			if n != last {
				last = n
				displayNum := n + 1
				title := fmt.Sprintf("Desktop %d", displayNum)
				desktopItem.SetTitle(title)
				systray.SetTooltip(title)
				systray.SetIcon(makeNumberIcon(int(displayNum)))
			}
			time.Sleep(250 * time.Millisecond)
		}
	}()
}

func onExit() {
	// nothing special
}
