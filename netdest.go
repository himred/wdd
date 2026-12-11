package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/store"
)

// SFTP and SMB destinations from the pages. SFTP: wdd can make the key the server will
// accept (its public line is shown to be copied in authorized_keys), the
// admin confirms the key of the server before any credential is sent, then
// wdd logs in and writes a test file.

// sftpKey is a key made for a destination being added; the private part
// never leaves the server.
type sftpKey struct {
	private, public string
	at              time.Time
}

var (
	sftpKeysMu sync.Mutex
	sftpKeys   = map[string]sftpKey{}
)

const sftpKeyLife = time.Hour

// handleSFTPKey makes a key for a new SFTP destination.
func (a *app) handleSFTPKey(w http.ResponseWriter, r *http.Request) {
	priv, pub, err := dest.NewSSHKey("wdd@" + time.Now().Format("2006-01-02"))
	if err != nil {
		serverError(w, err)
		return
	}
	b := make([]byte, 12)
	rand.Read(b)
	id := hex.EncodeToString(b)
	sftpKeysMu.Lock()
	for k, v := range sftpKeys {
		if time.Since(v.at) > sftpKeyLife {
			delete(sftpKeys, k)
		}
	}
	sftpKeys[id] = sftpKey{private: priv, public: pub, at: time.Now()}
	sftpKeysMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"id": id, "public_key": pub})
}

// sftpIn is the config of a new SFTP destination as the page sends it.
type sftpIn struct {
	dest.SFTPConfig
	KeyID string `json:"key_id,omitempty"`
}

// prepareSFTP checks a new SFTP destination and rewrites its config as it is
// stored. It answers the request itself when it returns false: the server
// key to confirm, or why the server refuses.
func (a *app) prepareSFTP(w http.ResponseWriter, r *http.Request, d *store.Destination) bool {
	var in sftpIn
	if err := json.Unmarshal(d.Config, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"sftp config: " + err.Error()})
		return false
	}
	c := in.SFTPConfig
	if in.KeyID != "" {
		sftpKeysMu.Lock()
		k, ok := sftpKeys[in.KeyID]
		sftpKeysMu.Unlock()
		if !ok || time.Since(k.at) > sftpKeyLife {
			writeJSON(w, http.StatusBadRequest, apiError{"sftp: key expired"})
			return false
		}
		c.PrivateKey, c.Key = k.private, ""
	}
	if c.Dir == "" {
		c.Dir = "."
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	fp, err := dest.SFTPHostKey(ctx, c)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return false
	}
	if !slices.Contains(c.HostKeys, fp) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "sftp: confirm the host key", "kind": "host_key", "fingerprint": fp})
		return false
	}
	c.HostKeys = []string{fp}
	if err := dest.SFTPCheck(ctx, c); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return false
	}
	if in.KeyID != "" {
		sftpKeysMu.Lock()
		delete(sftpKeys, in.KeyID)
		sftpKeysMu.Unlock()
	}
	d.Config, _ = json.Marshal(c)
	return true
}

// prepareSMB checks a new SMB destination (login, share, test file) and
// rewrites its config as it is stored; it answers the request itself when it
// returns false.
func (a *app) prepareSMB(w http.ResponseWriter, r *http.Request, d *store.Destination) bool {
	var c dest.SMBConfig
	if err := json.Unmarshal(d.Config, &c); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"smb config: " + err.Error()})
		return false
	}
	c = c.Clean()
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	if err := dest.SMBCheck(ctx, c); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return false
	}
	d.Config, _ = json.Marshal(c)
	return true
}

// prepareWebDAV checks a new WebDAV destination (login, directory, test
// file) and rewrites its config as it is stored. A certificate the system
// does not trust is shown to be confirmed, then pinned. It answers the
// request itself when it returns false.
func (a *app) prepareWebDAV(w http.ResponseWriter, r *http.Request, d *store.Destination) bool {
	var c dest.WebDAVConfig
	if err := json.Unmarshal(d.Config, &c); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"webdav config: " + err.Error()})
		return false
	}
	c = c.Clean()
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	err := dest.WebDAVCheck(ctx, c)
	var ce *dest.CertError
	if errors.As(err, &ce) && ce.Fingerprint != "" && ce.Fingerprint != c.TLSFingerprint {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "webdav: confirm the certificate", "kind": "tls_cert", "fingerprint": ce.Fingerprint})
		return false
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return false
	}
	d.Config, _ = json.Marshal(c)
	return true
}

// prepareFTP checks a new FTP destination (login, directory, test file) and rewrites its config as it is stored. A certificate the system
// does not trust is shown to be confirmed, then pinned. It answers the
// request itself when it returns false.
func (a *app) prepareFTP(w http.ResponseWriter, r *http.Request, d *store.Destination) bool {
	var c dest.FTPConfig
	if err := json.Unmarshal(d.Config, &c); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"ftp config: " + err.Error()})
		return false
	}
	c = c.Clean()
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	err := dest.FTPCheck(ctx, c)
	var ce *dest.CertError
	if errors.As(err, &ce) && ce.Fingerprint != "" && ce.Fingerprint != c.TLSFingerprint {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "ftp: confirm the certificate", "kind": "tls_cert", "fingerprint": ce.Fingerprint})
		return false
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return false
	}
	d.Config, _ = json.Marshal(c)
	return true
}

// publicDest is a destination as the pages see it: the secrets of an SFTP
// or SMB one are left out.
func publicDest(d *store.Destination) *store.Destination {
	if d == nil {
		return d
	}
	var pub any
	switch d.Kind {
	case dest.KindSFTP:
		var c dest.SFTPConfig
		if err := json.Unmarshal(d.Config, &c); err != nil {
			log.Printf("destination %q: %v", d.Name, err)
		}
		pub = c.Public()
	case dest.KindSMB:
		var c dest.SMBConfig
		if err := json.Unmarshal(d.Config, &c); err != nil {
			log.Printf("destination %q: %v", d.Name, err)
		}
		pub = c.Public()
	case dest.KindWebDAV:
		var c dest.WebDAVConfig
		if err := json.Unmarshal(d.Config, &c); err != nil {
			log.Printf("destination %q: %v", d.Name, err)
		}
		pub = c.Public()
	case dest.KindFTP:
		var c dest.FTPConfig
		if err := json.Unmarshal(d.Config, &c); err != nil {
			log.Printf("destination %q: %v", d.Name, err)
		}
		pub = c.Public()
	default:
		return d
	}
	cp := *d
	cp.Config, _ = json.Marshal(pub)
	return &cp
}
