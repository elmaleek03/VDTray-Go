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
	"time"
	"unsafe"

	"github.com/getlantern/systray"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/sys/windows"
)

var (
	// Windows API for SystemTray and DPI
	user32                     = windows.NewLazySystemDLL("user32.dll")
	shcore                     = windows.NewLazySystemDLL("Shcore.dll")
	procSetProcessDpiAwareness = shcore.NewProc("SetProcessDpiAwareness")
	procSetProcessDPIAware     = user32.NewProc("SetProcessDPIAware")

	//Hotkey
	procRegisterHotKey      = user32.NewProc("RegisterHotKey")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procGetForegroundWindow = user32.NewProc("GetForegroundWindow")
)

// constants from WinAPI
const (
	// PROCESS_DPI_AWARENESS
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

// Change to full filename if needed, e.g. "C:\\Tools\\VirtualDesktopAccessor.dll"
var vdaDLL = windows.NewLazyDLL("VirtualDesktopAccessor.dll")

const (
	WM_HOTKEY = 0x0312
	MOD_ALT   = 0x0001
	MOD_SHIFT = 0x0004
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

var (
	procGetCurrentDesktopNumber   = vdaDLL.NewProc("GetCurrentDesktopNumber")
	procGoToDesktopNumber         = vdaDLL.NewProc("GoToDesktopNumber")
	procMoveWindowToDesktopNumber = vdaDLL.NewProc("MoveWindowToDesktopNumber")
)

// getCurrentDesktopNumber calls VirtualDesktopAccessor.dll:GetCurrentDesktopNumber()
// Returns 0-based desktop index (0,1,2,...) or error if -1.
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

func goToDesktopNumber(idx int32) error {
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

	// foreground window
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

func registerHotKey(id int, mods uint, vk uint) error {
	r1, _, err := procRegisterHotKey.Call(
		0, // hWnd = 0 → thread-level hotkey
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
	case id >= 1 && id <= 9:
		// Alt+1..9 → switch desktop
		idx := int32(id - 1)
		if err := goToDesktopNumber(idx); err != nil {
			log.Println("goToDesktopNumber:", err)
		}

	case id >= 101 && id <= 109:
		// Alt+Shift+1..9 → move window AND switch to that desktop
		idx := int32(id - 101)
		if err := moveForegroundWindowToDesktop(idx); err != nil {
			log.Println("moveForegroundWindowToDesktop:", err)
			return
		}

		// optional tiny delay if your system is finicky
		// time.Sleep(50 * time.Millisecond)

		if err := goToDesktopNumber(idx); err != nil {
			log.Println("goToDesktopNumber after move:", err)
		}
	}
}

// Runs in its own OS thread so GetMessageW sees WM_HOTKEY
func hotkeyLoop() {
	runtime.LockOSThread()
	// Alt+1..9  → switch desktop
	for i := 1; i <= 9; i++ {
		id := i
		vk := uint('0' + i) // '1'..'9'
		if err := registerHotKey(id, MOD_ALT, vk); err != nil {
			log.Println("registerHotKey Alt+", i, ":", err)
		}
	}
	// Alt+Shift+1..9  → move window
	for i := 1; i <= 9; i++ {
		id := 100 + i
		vk := uint('0' + i)
		if err := registerHotKey(id, MOD_ALT|MOD_SHIFT, vk); err != nil {
			log.Println("registerHotKey Alt+Shift+", i, ":", err)
		}
	}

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

func main() {
	// On Windows, build with:
	//   go build -ldflags "-H=windowsgui"
	// to hide the console window.
	enableDPIAwareness()
	loadIconFont()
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

	// Poll virtual desktop in a separate goroutine
	go func() {
		var last int32 = -1

		for {
			n, err := getCurrentDesktopNumber()
			if err != nil {
				// If DLL not found or unsupported build, show error in tooltip once.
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

				// update tray icon to show the number
				systray.SetIcon(makeNumberIcon(int(displayNum)))
			}

			time.Sleep(250 * time.Millisecond)
		}
	}()
}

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
		Size:    20, // good for 32x32 icon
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

	const size = 32 // 32x32 icon

	img := image.NewRGBA(image.Rect(0, 0, size, size))

	// Transparent background
	draw.Draw(img, img.Bounds(), &image.Uniform{color.RGBA{0, 0, 0, 0}}, image.Point{}, draw.Src)

	label := fmt.Sprintf("%d", num)

	// Colors
	white := image.NewUniform(color.RGBA{255, 255, 255, 255})
	shadow := image.NewUniform(color.RGBA{0, 0, 0, 160}) // semi-transparent shadow

	// Use the same face you created in loadIconFont (Segoe UI ~20–22pt is good)
	d := &font.Drawer{
		Dst:  img,
		Src:  white,
		Face: iconFace,
	}

	bounds, _ := d.BoundString(label)
	textWidth := (bounds.Max.X - bounds.Min.X).Ceil()
	textHeight := (bounds.Max.Y - bounds.Min.Y).Ceil()

	x := (size - textWidth) / 2
	y := (size-textHeight)/2 - bounds.Min.Y.Ceil()

	// 1) Draw a soft shadow behind (offset by +1,+1)
	dShadow := &font.Drawer{
		Dst:  img,
		Src:  shadow,
		Face: iconFace,
		Dot:  fixed.P(x+1, y+1),
	}
	dShadow.DrawString(label)

	// 2) Draw the white text on top, and “fake bold” by drawing twice
	d.Dot = fixed.P(x, y)
	d.DrawString(label)
	d.Dot = fixed.P(x, y-1) // slight vertical overlap to thicken
	d.DrawString(label)

	// Encode as PNG
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		return nil
	}
	pngData := pngBuf.Bytes()

	// Build ICO
	ico := &bytes.Buffer{}

	// ICONDIR
	ico.Write([]byte{0x00, 0x00}) // reserved
	ico.Write([]byte{0x01, 0x00}) // type = icon
	ico.Write([]byte{0x01, 0x00}) // count = 1

	// ICONDIRENTRY
	ico.Write([]byte{size, size}) // width, height
	ico.Write([]byte{0x00, 0x00}) // color count, reserved
	ico.Write([]byte{0x01, 0x00}) // planes
	ico.Write([]byte{0x20, 0x00}) // bit count = 32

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

func onExit() {
	// Nothing special to clean up here
}
