//go:build windows

package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Config lives in %APPDATA%\SyncDoc\config.json. The token is encrypted with
// DPAPI, so it can only be read by the same Windows account.
type Config struct {
	Server   string `json:"server"`
	Username string `json:"username"`
	Folder   string `json:"folder"`
	Paused   bool   `json:"paused,omitempty"`
	TokenEnc string `json:"token,omitempty"`
	Token    string `json:"-"`
}

func appDir() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "SyncDoc")
}

func configFile() string { return filepath.Join(appDir(), "config.json") }
func stateFile() string  { return filepath.Join(appDir(), "state.json") }
func logFile() string    { return filepath.Join(appDir(), "syncdoc.log") }

func defaultFolder() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "SyncDoc")
}

func loadConfig() *Config {
	c := &Config{}
	if b, err := os.ReadFile(configFile()); err == nil {
		_ = json.Unmarshal(b, c)
	}
	if c.TokenEnc != "" {
		if raw, err := base64.StdEncoding.DecodeString(c.TokenEnc); err == nil {
			if tok, err := unprotect(raw); err == nil {
				c.Token = string(tok)
			}
		}
	}
	if c.Folder == "" {
		c.Folder = defaultFolder()
	}
	return c
}

func (c *Config) save() error {
	c.TokenEnc = ""
	if c.Token != "" {
		enc, err := protect([]byte(c.Token))
		if err != nil {
			return err
		}
		c.TokenEnc = base64.StdEncoding.EncodeToString(enc)
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	if err := os.MkdirAll(appDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(configFile(), b, 0o600)
}

func (c *Config) complete() bool { return c.Server != "" && c.Token != "" && c.Folder != "" }

// ---------- DPAPI ----------

func blob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func takeBlob(out *windows.DataBlob) []byte {
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...)
}

func protect(data []byte) ([]byte, error) {
	var out windows.DataBlob
	if err := windows.CryptProtectData(blob(data), nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(&out), nil
}

func unprotect(data []byte) ([]byte, error) {
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(blob(data), nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return takeBlob(&out), nil
}

// ---------- start with Windows ----------

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

func autostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue("SyncDoc")
	return err == nil
}

func setAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		err := k.DeleteValue("SyncDoc")
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue("SyncDoc", `"`+exe+`" --background`)
}
