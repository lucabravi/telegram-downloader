package tgram

import (
	"testing"

	"github.com/gotd/td/tg"

	"github.com/lucabravi/telegram-downloader/internal/bot"
)

func TestMedia(t *testing.T) {
	document := &tg.Document{Size: 5 << 30, DCID: 4, MimeType: "video/x-matroska", Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeVideo{}}}
	m := &tg.Message{ID: 7, Media: &tg.MessageMediaDocument{Document: document}}
	if got, ok := mediaOf(m); !ok || got.name != "video-7.mkv" || got.size != 5<<30 || got.dc != 4 {
		t.Fatalf("%+v", got)
	}
	document.Attributes = append(document.Attributes, &tg.DocumentAttributeFilename{FileName: "Nome.mkv"})
	if got := fileOf(m); got == nil || got.Name != "Nome.mkv" {
		t.Fatalf("%+v", got)
	}
	m.Media = &tg.MessageMediaPhoto{Photo: &tg.Photo{Sizes: []tg.PhotoSizeClass{
		&tg.PhotoSize{Type: "m", Size: 10}, &tg.PhotoSizeProgressive{Type: "y", Sizes: []int{5, 90}}, &tg.PhotoStrippedSize{Type: "i"},
	}}}
	if got, _ := mediaOf(m); got.size != 90 || got.location.(*tg.InputPhotoFileLocation).ThumbSize != "y" || got.name != "foto-7.jpg" {
		t.Fatalf("%+v", got)
	}
	for _, other := range []tg.MessageMediaClass{nil, &tg.MessageMediaPoll{}, &tg.MessageMediaDocument{Document: &tg.DocumentEmpty{}}} {
		if m.Media = other; fileOf(m) != nil {
			t.Fatalf("%T", other)
		}
	}
}

func TestPeerIDs(t *testing.T) {
	for _, test := range []struct {
		peer tg.PeerClass
		want int64
	}{{&tg.PeerUser{UserID: 5}, 5}, {&tg.PeerChat{ChatID: 6}, -6}, {&tg.PeerChannel{ChannelID: 7}, -1000000000007}} {
		if got := peerID(test.peer); got != test.want {
			t.Errorf("%v: %d", test.peer, got)
		}
	}
}

func TestRender(t *testing.T) {
	text, entities, keyboard, err := render(bot.Outgoing{HTML: "⬇️ <b>In corso</b>\n<code>a &amp; __b__ &lt;x&gt;.mkv</code>", Buttons: [][]bot.Button{{{Label: "Ferma", Data: "stop:1"}}}})
	if err != nil || text != "⬇️ In corso\na & __b__ <x>.mkv" || len(entities) != 2 || keyboard == nil {
		t.Fatalf("%q %v %v %v", text, entities, keyboard, err)
	}
	if _, _, keyboard, _ := render(bot.Outgoing{HTML: "x"}); keyboard != nil {
		t.Fatal("tastiera inattesa")
	}
}
