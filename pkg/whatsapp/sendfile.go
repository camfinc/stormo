package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// MaxVideo is the largest MP4 sent as a video that plays in the chat; a larger one goes as a
// document. 16 MB is what WhatsApp's Business platform documents for a video message: kept as a
// safe floor every client takes (the app itself may send larger ones).
const MaxVideo = 16 << 20

// ErrUpload marks a SendFile that failed while uploading the file: nothing reached the chat.
var ErrUpload = errors.New("whatsapp: upload")

// SendFile posts a file on the agent's own account, unprompted like Send: an MP4 every WhatsApp
// client plays (H.264 video, AAC sound if any: probeMP4) up to MaxVideo as a video with caption
// under it (its header moved first, a preview picture when the host can make one), anything else as a document named name with caption after it as a message. A caption
// over maxCaption follows as messages either way. sentAs is "video" or "document". The upload
// happens before the account's lane is taken, so a large file does not hold up the agent's replies.
func (c *Connector) SendFile(ctx context.Context, chat types.JID, data []byte, name, caption string) (ids []types.MessageID, sentAs string, err error) {
	if !c.connected() {
		return nil, "", ErrNotConnected
	}
	if len(data) == 0 {
		return nil, "", errors.New("whatsapp: the file is empty")
	}
	caption = strings.TrimSpace(caption)
	rest := ""
	if len([]rune(caption)) > maxCaption {
		caption, rest = "", caption
	}
	var m *waE2E.Message
	var excerpt string
	if v, ok := probeMP4(data); ok && len(data) <= MaxVideo {
		sentAs = "video"
		// the header first, so a phone plays it as it streams; a preview for the chat's tile
		data = faststart(data)
		thumb := c.thumbnail(ctx, data, v.Seconds)
		up, err := c.upload(ctx, data, whatsmeow.MediaVideo)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrUpload, err)
		}
		vid := &waE2E.VideoMessage{Mimetype: proto.String("video/mp4"), URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath),
			MediaKey: up.MediaKey, FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
			StreamingSidecar: up.StreamingSidecar}
		if v.Seconds > 0 {
			vid.Seconds = proto.Uint32(v.Seconds)
		}
		if v.Width > 0 && v.Height > 0 {
			vid.Width, vid.Height = proto.Uint32(v.Width), proto.Uint32(v.Height)
		}
		if len(thumb) > 0 {
			vid.JPEGThumbnail = thumb
		}
		if caption != "" {
			vid.Caption = proto.String(caption)
		}
		m, excerpt = &waE2E.Message{VideoMessage: vid}, "[video] "+caption
	} else {
		sentAs = "document"
		name = fileName(name)
		up, err := c.upload(ctx, data, whatsmeow.MediaDocument)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrUpload, err)
		}
		doc := &waE2E.DocumentMessage{Mimetype: proto.String(documentMIME(name, data)), URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath),
			MediaKey: up.MediaKey, FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
			FileName: proto.String(name), Title: proto.String(name)}
		// a document's caption goes as a message after it: every client shows that
		if caption != "" {
			caption, rest = "", strings.TrimSpace(caption+"\n\n"+rest)
		}
		m, excerpt = &waE2E.Message{DocumentMessage: doc}, "[document] "+name
	}
	c.lane.Lock()
	defer c.lane.Unlock()
	id, err := c.send(ctx, chat, m)
	if err != nil {
		return nil, "", err
	}
	_, _ = c.db.ExecContext(ctx, `INSERT OR REPLACE INTO stormo_sent(id,chat,excerpt,at) VALUES (?,?,?,?)`, id, chat.ToNonAD().String(), clean(excerpt, 200), time.Now().Unix())
	c.log(ctx, logKey(chat), Line{ID: string(id), At: time.Now(), Mine: true, Text: strings.TrimSpace(excerpt)})
	ids = []types.MessageID{id}
	if rest != "" {
		more, err := c.post(ctx, chat, rest, nil, true)
		return append(ids, more...), sentAs, err
	}
	return ids, sentAs, nil
}

// fileName is name as a document's shown name: its last element, without control characters, at
// most 200 characters ("file" when nothing is left).
func fileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, path.Base(strings.ReplaceAll(name, "\\", "/")))
	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > 200 {
		name = string(r[len(r)-200:])
	}
	if name == "" || name == "." || name == "/" {
		return "file"
	}
	return name
}

// documentTypes are the media types of the files agents send most, by extension: fixed, so a
// document's type does not depend on the host's MIME tables.
var documentTypes = map[string]string{
	".pdf": "application/pdf", ".txt": "text/plain", ".csv": "text/csv", ".md": "text/markdown",
	".json": "application/json", ".html": "text/html", ".zip": "application/zip",
	".doc": "application/msword", ".xls": "application/vnd.ms-excel", ".ppt": "application/vnd.ms-powerpoint",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".mp4":  "video/mp4", ".m4v": "video/x-m4v", ".mov": "video/quicktime", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".ogg": "audio/ogg", ".wav": "audio/wav",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".heic": "image/heic", ".svg": "image/svg+xml",
}

// documentMIME is name's media type by its extension, else what its bytes look like.
func documentMIME(name string, data []byte) string {
	if t, ok := documentTypes[strings.ToLower(path.Ext(name))]; ok {
		return t
	}
	t, _, _ := strings.Cut(http.DetectContentType(data), ";")
	return t
}
