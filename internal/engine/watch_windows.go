//go:build windows

package engine

import (
	"context"
	"time"

	"golang.org/x/sys/windows"
)

// Watch calls changed whenever something moves below root (recursive, cheap:
// the OS only signals that "something" changed; the sync cycle rescans).
func Watch(ctx context.Context, root string, changed func()) {
	const filter = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE
	for ctx.Err() == nil {
		h, err := windows.FindFirstChangeNotification(root, true, filter)
		if err != nil {
			sleep(ctx, 30*time.Second)
			continue
		}
		for ctx.Err() == nil {
			ev, err := windows.WaitForSingleObject(h, 1000)
			if err != nil {
				break
			}
			if ev == windows.WAIT_OBJECT_0 {
				changed()
				if err := windows.FindNextChangeNotification(h); err != nil {
					break
				}
			}
		}
		_ = windows.FindCloseChangeNotification(h)
	}
}

func hideFile(p string) {
	if ptr, err := windows.UTF16PtrFromString(p); err == nil {
		if attrs, err := windows.GetFileAttributes(ptr); err == nil {
			_ = windows.SetFileAttributes(ptr, attrs|windows.FILE_ATTRIBUTE_HIDDEN)
		}
	}
}
