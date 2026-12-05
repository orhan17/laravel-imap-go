package imap

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"unicode"

	"go.laravel.com/storage"
)

// Attachment is a file of a message, or an inline image.
type Attachment struct {
	// Name is the file name the sender gave, decoded to UTF-8. It may be
	// empty, and it may hold anything, such as "../../etc/passwd": Save
	// uses SafeName.
	Name string `json:"name"`
	// ContentType is the type the sender declared, such as "image/png".
	ContentType string `json:"content_type"`
	// Disposition is "attachment", "inline", or "" when the part didn't say.
	Disposition string `json:"disposition"`
	// ContentID is the ID an HTML body refers to an inline image by, as in
	// <img src="cid:...">, without angle brackets.
	ContentID string `json:"content_id"`
	// Size is the size of Content in bytes.
	Size int `json:"size"`
	// Content is the decoded file. It isn't marshaled to JSON, so a queued
	// event stays small: a queued listener that needs it fetches the
	// message again, with Query(m.Folder).Find(ctx, m.UID).
	Content []byte `json:"-"`

	index int
}

// MimeType returns the type of the file from its content, which, unlike
// ContentType, the sender can't choose.
func (a *Attachment) MimeType() string {
	if len(a.Content) == 0 {
		return "application/octet-stream"
	}
	detected, _, _ := strings.Cut(http.DetectContentType(a.Content), ";")

	return detected
}

// Extension returns the file's extension without the dot, from its name or
// else from its ContentType, or "".
func (a *Attachment) Extension() string {
	if ext := path.Ext(a.SafeName()); ext != "" && ext != "." {
		return strings.ToLower(ext[1:])
	}

	return extensionOf(a.ContentType)
}

// extensions are the usual extensions of common types, where the system's
// table may list a rarer one first, such as .jfif for JPEG.
var extensions = map[string]string{
	"text/plain":      "txt",
	"text/html":       "html",
	"text/calendar":   "ics",
	"message/rfc822":  "eml",
	"image/jpeg":      "jpg",
	"image/png":       "png",
	"image/gif":       "gif",
	"application/pdf": "pdf",
	"application/zip": "zip",
}

func extensionOf(contentType string) string {
	if ext, ok := extensions[strings.ToLower(contentType)]; ok {
		return ext
	}
	if exts, _ := mime.ExtensionsByType(contentType); len(exts) > 0 {
		return exts[0][1:]
	}

	return ""
}

// SafeName returns Name without directories and characters a file name
// can't hold, or, for a name that has nothing left, "attachment-N" with the
// extension of ContentType, N being the part's number in the message.
func (a *Attachment) SafeName() string {
	name := a.Name
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		// Format characters, such as the right-to-left override, can make
		// "invoice\u202efdp.exe" show as "invoiceexe.pdf".
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune(`<>:"|?*`, r) {
			return -1
		}

		return r
	}, name)
	name = strings.Trim(strings.TrimSpace(name), ".")
	if len(name) > 200 {
		ext := path.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		name = strings.ToValidUTF8(name[:200-len(ext)], "") + ext
	}
	if name != "" {
		return name
	}

	name = "attachment-" + strconv.Itoa(max(a.index, 1))
	if ext := extensionOf(a.ContentType); ext != "" {
		name += "." + ext
	}

	return name
}

// Save writes the file to directory on the application's default disk,
// under its SafeName, and returns its path on the disk.
func (a *Attachment) Save(ctx context.Context, directory string) (string, error) {
	return a.SaveTo(ctx, storage.From(ctx), directory)
}

// SaveTo writes the file to directory on disk, such as storage.Use("s3"),
// under its SafeName, and returns its path on the disk.
func (a *Attachment) SaveTo(ctx context.Context, disk *storage.Disk, directory string) (string, error) {
	if disk == nil {
		return "", errors.New("imap: saving an attachment needs a disk")
	}

	return a.SaveAs(ctx, disk, path.Join(directory, a.SafeName()))
}

// SaveAs writes the file to name on disk, a path of your choosing.
func (a *Attachment) SaveAs(ctx context.Context, disk *storage.Disk, name string) (string, error) {
	if disk == nil {
		return "", errors.New("imap: saving an attachment needs a disk")
	}
	if err := disk.Put(ctx, name, a.Content); err != nil {
		return "", err
	}

	return name, nil
}
