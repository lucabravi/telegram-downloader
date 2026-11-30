package tgram

import (
	"fmt"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/lucabravi/telegram-downloader/internal/bot"
)

// media è un file da scaricare.
type media struct {
	location tg.InputFileLocationClass
	size     int64
	dc       int
	name     string
}

// extensions sono quelle dei tipi per cui il sottotipo MIME non va bene.
var extensions = map[string]string{
	"video/x-matroska": ".mkv", "video/quicktime": ".mov", "audio/mpeg": ".mp3", "audio/ogg": ".ogg", "audio/x-wav": ".wav",
	"image/jpeg": ".jpg", "application/x-tgsticker": ".tgs", "text/plain": ".txt", "application/x-rar-compressed": ".rar", "application/vnd.rar": ".rar",
}

func extension(mime string) string {
	if known := extensions[mime]; known != "" {
		return known
	}
	_, subtype, _ := strings.Cut(mime, "/")
	if subtype == "" || strings.ContainsAny(subtype, "./+;-") || subtype == "octet" {
		return ""
	}
	return "." + subtype
}

func mediaOf(m *tg.Message) (media, bool) {
	switch content := m.Media.(type) {
	case *tg.MessageMediaDocument:
		document, ok := content.Document.(*tg.Document)
		if !ok {
			return media{}, false
		}
		name, kind := "", "file"
		for _, attribute := range document.Attributes {
			switch attribute := attribute.(type) {
			case *tg.DocumentAttributeFilename:
				name = attribute.FileName
			case *tg.DocumentAttributeVideo:
				kind = "video"
			case *tg.DocumentAttributeAudio:
				kind = "audio"
			}
		}
		if name == "" {
			name = fmt.Sprintf("%s-%d%s", kind, m.ID, extension(document.MimeType))
		}
		return media{document.AsInputDocumentFileLocation(""), document.Size, document.DCID, name}, true
	case *tg.MessageMediaPhoto:
		photo, ok := content.Photo.(*tg.Photo)
		if !ok {
			return media{}, false
		}
		best, size := "", 0
		for _, item := range photo.Sizes {
			switch item := item.(type) {
			case *tg.PhotoSize:
				if item.Size > size {
					best, size = item.Type, item.Size
				}
			case *tg.PhotoSizeProgressive:
				for _, value := range item.Sizes {
					if value > size {
						best, size = item.Type, value
					}
				}
			}
		}
		if best == "" {
			return media{}, false
		}
		location := &tg.InputPhotoFileLocation{ID: photo.ID, AccessHash: photo.AccessHash, FileReference: photo.FileReference, ThumbSize: best}
		return media{location, int64(size), photo.DCID, fmt.Sprintf("foto-%d.jpg", m.ID)}, true
	}
	return media{}, false
}

func fileOf(m *tg.Message) *bot.File {
	found, ok := mediaOf(m)
	if !ok {
		return nil
	}
	return &bot.File{Name: found.name, Size: found.size}
}
