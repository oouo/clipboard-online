package utils

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"reflect"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	log "github.com/sirupsen/logrus"
	"golang.org/x/image/bmp"
	"golang.org/x/sys/windows"
)

const (
	TypeText    = "text"
	TypeFile    = "file"
	TypeMedia   = "media"
	TypeBitmap  = "bitmap"
	TypeUnknown = "unknown"
)

var clipboard ClipboardService
var Formats = []uint32{win.CF_HDROP, win.CF_DIBV5, win.CF_UNICODETEXT}

// Clipboard returns an object that provides access to the system clipboard.
func Clipboard() *ClipboardService {
	return &clipboard
}

// ClipboardService provides access to the system clipboard.
type ClipboardService struct {
	hwnd                     win.HWND
	contentsChangedPublisher walk.EventPublisher
}

// SetOwnerWindow 在启动 HTTP 服务前设置窗口, 避免清空剪贴板后写入时没有所有者.
func (c *ClipboardService) SetOwnerWindow(hwnd win.HWND) {
	c.hwnd = hwnd
}

// ContentsChanged returns an Event that you can attach to for handling
// clipboard content changes.
func (c *ClipboardService) ContentsChanged() *walk.Event {
	return c.contentsChangedPublisher.Event()
}

// Clear clears the contents of the clipboard.
func (c *ClipboardService) Clear() error {
	return c.withOpenClipboard(func() error {
		if !win.EmptyClipboard() {
			return lastError("EmptyClipboard")
		}

		return nil
	})
}

// ContainsText returns whether the clipboard currently contains text data.
func (c *ClipboardService) ContainsText() (available bool, err error) {
	err = c.withOpenClipboard(func() error {
		available = win.IsClipboardFormatAvailable(win.CF_UNICODETEXT)

		return nil
	})

	return
}

// ContentType returns the type of current data of the clipboard
func (c *ClipboardService) ContentType() (string, error) {
	var format uint32
	err := c.withOpenClipboard(func() error {
		for _, f := range Formats {
			isAvaliable := win.IsClipboardFormatAvailable(f)
			if isAvaliable {
				format = f
				return nil
			}
		}
		return lastError("get content type of clipboard")
	})
	if err != nil {
		return "", err
	}
	switch format {
	case win.CF_HDROP:
		return TypeFile, nil
	case win.CF_DIBV5:
		return TypeBitmap, nil
	case win.CF_UNICODETEXT:
		return TypeText, nil
	default:
		return TypeUnknown, nil
	}
}

// Text returns the current text data of the clipboard.
func (c *ClipboardService) Text() (text string, err error) {
	err = c.withOpenClipboard(func() error {
		hMem := win.HGLOBAL(win.GetClipboardData(win.CF_UNICODETEXT))
		if hMem == 0 {
			return lastError("GetClipboardData")
		}

		p := win.GlobalLock(hMem)
		if p == nil {
			return lastError("GlobalLock()")
		}
		defer win.GlobalUnlock(hMem)

		text = win.UTF16PtrToString((*uint16)(p))

		return nil
	})

	return
}

func int32Abs(val int32) uint32 {
	if val < 0 {
		return uint32(-val)
	}
	return uint32(val)
}

func (c *ClipboardService) Bitmap() (bmpBytes []byte, err error) {
	err = c.withOpenClipboard(func() error {
		hMem := win.HGLOBAL(win.GetClipboardData(win.CF_DIBV5))
		if hMem == 0 {
			return lastError("GetClipboardData")
		}

		p := win.GlobalLock(hMem)
		if p == nil {
			return lastError("GlobalLock()")
		}
		defer win.GlobalUnlock(hMem)

		header := (*win.BITMAPV5HEADER)(unsafe.Pointer(p))
		var biSizeImage uint32
		// BiSizeImage is 0 when use tencent TIM
		if header.BiBitCount == 32 {
			biSizeImage = 4 * int32Abs(header.BiWidth) * int32Abs(header.BiHeight)
		} else {
			biSizeImage = header.BiSizeImage
		}

		var data []byte
		sh := (*reflect.SliceHeader)(unsafe.Pointer(&data))
		sh.Data = uintptr(p)
		sh.Cap = int(header.BiSize + biSizeImage)
		sh.Len = int(header.BiSize + biSizeImage)

		// In this place, we omit AlphaMask to make sure the BiV5Header can be decoded by image/bmp
		// https://github.com/golang/image/blob/35266b937fa69456d24ed72a04d75eb6857f7d52/bmp/reader.go#L177
		if header.BiCompression == 3 && header.BV4RedMask == 0xff0000 && header.BV4GreenMask == 0xff00 && header.BV4BlueMask == 0xff {
			header.BiCompression = win.BI_RGB

			// always set alpha channel value as 0xFF to make image untransparent
			// to fix screenshot from PicPick is transparent when converted to png
			pixelStartAt := header.BiSize
			for i := pixelStartAt + 3; i < uint32(len(data)); i += 4 {
				data[i] = 0xff
			}
		}

		bmpFileSize := 14 + header.BiSize + biSizeImage
		bmpBytes = make([]byte, bmpFileSize)

		binary.LittleEndian.PutUint16(bmpBytes[0:], 0x4d42) // start with 'BM'
		binary.LittleEndian.PutUint32(bmpBytes[2:], bmpFileSize)
		binary.LittleEndian.PutUint16(bmpBytes[6:], 0)
		binary.LittleEndian.PutUint16(bmpBytes[8:], 0)
		binary.LittleEndian.PutUint32(bmpBytes[10:], 14+header.BiSize)
		copy(bmpBytes[14:], data[:])

		return nil
	})
	return
}

func (c *ClipboardService) Files() (filenames []string, err error) {
	err = c.withOpenClipboard(func() error {
		hMem := win.HGLOBAL(win.GetClipboardData(win.CF_HDROP))
		if hMem == 0 {
			return lastError("GetClipboardData")
		}
		p := win.GlobalLock(hMem)
		if p == nil {
			return lastError("GlobalLock()")
		}
		defer win.GlobalUnlock(hMem)
		filesCount := win.DragQueryFile(win.HDROP(p), 0xFFFFFFFF, nil, 0)
		filenames = make([]string, 0, filesCount)
		buf := make([]uint16, win.MAX_PATH)
		for i := uint(0); i < filesCount; i++ {
			win.DragQueryFile(win.HDROP(p), i, &buf[0], win.MAX_PATH)
			log.WithField("gbk", windows.UTF16ToString(buf)).Info("filename")
			filenames = append(filenames, windows.UTF16ToString(buf))
		}
		log.WithField("filesCount", filesCount).Info("file")
		return nil
	})
	if err != nil {
		return nil, err
	}
	return
}

// SetText sets the current text data of the clipboard.
func (c *ClipboardService) SetText(s string) error {
	return c.withOpenClipboard(func() error {
		if !win.EmptyClipboard() {
			return lastError("EmptyClipboard")
		}
		utf16, err := syscall.UTF16FromString(s)
		if err != nil {
			return err
		}

		hMem := win.GlobalAlloc(win.GMEM_MOVEABLE, uintptr(len(utf16)*2))
		if hMem == 0 {
			return lastError("GlobalAlloc")
		}

		p := win.GlobalLock(hMem)
		if p == nil {
			return lastError("GlobalLock()")
		}

		win.MoveMemory(p, unsafe.Pointer(&utf16[0]), uintptr(len(utf16)*2))

		win.GlobalUnlock(hMem)

		if 0 == win.SetClipboardData(win.CF_UNICODETEXT, win.HANDLE(hMem)) {
			// We need to free hMem.
			defer win.GlobalFree(hMem)

			return lastError("SetClipboardData")
		}

		// The system now owns the memory referred to by hMem.
		return nil
	})
}

// SetFiles sets the current file drop data of the clipboard.
func (c *ClipboardService) SetFiles(paths []string) error {
	return c.SetFilesWithBitmap(paths, nil)
}

// SetFilesWithBitmap 在同一次剪贴板会话中发布图片和文件, 优先提供位图.
func (c *ClipboardService) SetFilesWithBitmap(paths []string, bitmap image.Image) error {
	files, err := fileDropData(paths)
	if err != nil {
		return err
	}
	var dib []byte
	if bitmap != nil {
		dib, err = encodeDIB(bitmap)
		if err != nil {
			log.WithError(err).Warn("failed to encode clipboard bitmap, copying file only")
		}
	}

	return c.withOpenClipboard(func() error {
		if !win.EmptyClipboard() {
			return lastError("EmptyClipboard")
		}
		if len(dib) > 0 {
			if err := setClipboardBytes(win.CF_DIB, dib); err != nil {
				log.WithError(err).Warn("failed to set clipboard bitmap, copying file only")
			}
		}
		return setClipboardBytes(win.CF_HDROP, files)
	})
}

func encodeDIB(bitmap image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := bmp.Encode(&buf, bitmap); err != nil {
		return nil, err
	}
	// CF_DIB 从 BITMAPINFOHEADER 开始, 不包含 BMP 的 14 字节文件头.
	const fileHeaderSize = 14
	return buf.Bytes()[fileHeaderSize:], nil
}

func fileDropData(paths []string) ([]byte, error) {
	// DROPFILES 在 32 位和 64 位系统上都是 20 字节, 后接双零结尾的 UTF-16 路径列表.
	const headerSize = 20
	data := make([]byte, headerSize)
	binary.LittleEndian.PutUint32(data, headerSize) // pFiles
	binary.LittleEndian.PutUint32(data[16:], 1)     // fWide
	for _, path := range paths {
		name, err := syscall.UTF16FromString(path)
		if err != nil {
			return nil, err
		}
		for _, ch := range name {
			data = binary.LittleEndian.AppendUint16(data, ch)
		}
	}
	return binary.LittleEndian.AppendUint16(data, 0), nil
}

func setClipboardBytes(format uint32, data []byte) error {
	size := uintptr(len(data))
	hMem := win.GlobalAlloc(win.GHND, size)
	if hMem == 0 {
		return lastError("GlobalAlloc")
	}
	p := win.GlobalLock(hMem)
	if p == nil {
		win.GlobalFree(hMem)
		return lastError("GlobalLock")
	}
	win.MoveMemory(p, unsafe.Pointer(&data[0]), size)
	win.GlobalUnlock(hMem)

	// 写入成功后内存归系统所有, 失败时由调用方释放.
	if win.SetClipboardData(format, win.HANDLE(hMem)) == 0 {
		win.GlobalFree(hMem)
		return lastError("SetClipboardData")
	}
	return nil
}

// 所有请求共享同一个 Windows 剪贴板, 只串行执行打开到关闭之间的操作.
var systemClipboard = clipboardSession{open: win.OpenClipboard, close: win.CloseClipboard}

type clipboardSession struct {
	mu    sync.Mutex
	open  func(win.HWND) bool
	close func() bool
}

func (c *ClipboardService) withOpenClipboard(f func() error) error {
	return systemClipboard.run(c.hwnd, f)
}

func (s *clipboardSession) run(hwnd win.HWND, f func() error) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Windows 要求在打开剪贴板的线程上关闭它, 包括协程被重新调度的情况.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !s.open(hwnd) {
		return lastError("OpenClipboard")
	}
	defer func() {
		if s.close() {
			return
		}
		if err != nil {
			err = fmt.Errorf("CloseClipboard failed: %w", err)
			return
		}
		err = lastError("CloseClipboard")
	}()

	return f()
}

func lastError(name string) error {
	return errors.New(fmt.Sprintf("%s failed", name))
}
