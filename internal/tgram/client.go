// Package tgram collega il bot e i download a Telegram, con MTProto.
package tgram

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/message/entity"
	"github.com/gotd/td/telegram/message/html"
	"github.com/gotd/td/telegram/message/markup"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/telegram/message/unpack"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/lucabravi/telegram-downloader/internal/bot"
	"github.com/lucabravi/telegram-downloader/internal/fetch"
	"github.com/lucabravi/telegram-downloader/internal/queue"
	"github.com/lucabravi/telegram-downloader/internal/store"
)

// Handler riceve messaggi e pulsanti.
type Handler interface {
	HandleMessage(ctx context.Context, m bot.Message)
	HandleCallback(ctx context.Context, c bot.Callback)
}

// Config sono le credenziali e la cartella della sessione.
type Config struct {
	AppID   int
	AppHash string
	Token   string
	Dir     string
}

// Client è il collegamento con Telegram.
type Client struct {
	config  Config
	handler Handler
	peers   *updates.FileStorage
	online  atomic.Bool

	mu     sync.Mutex
	ready  chan struct{} // chiuso quando current si può usare
	active *connection
}

type connection struct {
	client *telegram.Client
	api    *tg.Client
	selfID int64
}

// New prepara il collegamento.
func New(config Config, handler Handler) *Client {
	return &Client{
		config: config, handler: handler, ready: make(chan struct{}),
		peers: updates.NewFileStorage(filepath.Join(config.Dir, "telegram-updates.json")),
	}
}

// Online indica se Telegram è collegato.
func (c *Client) Online() bool { return c.online.Load() }

// Run resta collegato finché il contesto non finisce.
func (c *Client) Run(ctx context.Context) {
	wait := 10 * time.Second
	for {
		started := time.Now()
		err := c.connect(ctx)
		c.online.Store(false)
		c.mu.Lock()
		if c.active != nil {
			c.active, c.ready = nil, make(chan struct{})
		}
		c.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 10*time.Minute {
			wait = 10 * time.Second
		}
		if flood, ok := tgerr.AsFloodWait(err); ok {
			wait = max(wait, flood)
		}
		log.Printf("Telegram scollegato, nuovo tentativo tra %s: %v", wait, err)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
		wait = min(wait*2, 5*time.Minute)
	}
}

func (c *Client) connect(ctx context.Context) error {
	dispatcher := tg.NewUpdateDispatcher()
	dispatcher.OnNewMessage(func(ctx context.Context, e tg.Entities, u *tg.UpdateNewMessage) error {
		c.message(ctx, e, u.Message)
		return nil
	})
	dispatcher.OnNewChannelMessage(func(ctx context.Context, e tg.Entities, u *tg.UpdateNewChannelMessage) error {
		c.message(ctx, e, u.Message)
		return nil
	})
	dispatcher.OnBotCallbackQuery(func(ctx context.Context, e tg.Entities, u *tg.UpdateBotCallbackQuery) error {
		chatID := peerID(u.Peer)
		c.handler.HandleCallback(ctx, bot.Callback{QueryID: u.QueryID, ChatID: chatID, Username: username(e, u.Peer), Data: string(u.Data)})
		return nil
	})
	// Lo stato salvato fa ricevere anche i messaggi arrivati mentre il bot era spento.
	manager := updates.New(updates.Config{Handler: dispatcher, Storage: c.peers, AccessHasher: c.peers, BeforeRun: updates.BeforeRunBuffer})
	client := telegram.NewClient(c.config.AppID, c.config.AppHash, telegram.Options{
		SessionStorage: &session.FileStorage{Path: filepath.Join(c.config.Dir, "telegram-session.json")},
		UpdateHandler:  manager,
		OnConnectionState: func(state telegram.ConnectionState) {
			c.online.Store(state == telegram.ConnectionStateReady)
		},
	})
	return client.Run(ctx, func(ctx context.Context) error {
		status, err := client.Auth().Status(ctx)
		if err != nil {
			return err
		}
		if !status.Authorized {
			if _, err := client.Auth().Bot(ctx, c.config.Token); err != nil {
				return err
			}
		}
		self, err := client.Self(ctx)
		if err != nil {
			return err
		}
		log.Printf("Telegram collegato come @%s", self.Username)
		c.mu.Lock()
		c.active = &connection{client, client.API(), self.ID}
		close(c.ready)
		c.mu.Unlock()
		return manager.Run(ctx, client.API(), self.ID, updates.AuthOptions{IsBot: true})
	})
}

// wait aspetta il collegamento.
func (c *Client) wait(ctx context.Context) (*connection, error) {
	for {
		c.mu.Lock()
		active, ready := c.active, c.ready
		c.mu.Unlock()
		if active != nil {
			return active, nil
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// ---------- Chat ----------

const channelOffset = 1_000_000_000_000

// peerID usa gli stessi identificativi della versione Python: utenti positivi, gruppi negativi,
// canali e supergruppi con prefisso -100.
func peerID(peer tg.PeerClass) int64 {
	switch peer := peer.(type) {
	case *tg.PeerUser:
		return peer.UserID
	case *tg.PeerChat:
		return -peer.ChatID
	case *tg.PeerChannel:
		return -channelOffset - peer.ChannelID
	}
	return 0
}

func username(e tg.Entities, peer tg.PeerClass) string {
	switch peer := peer.(type) {
	case *tg.PeerUser:
		if user := e.Users[peer.UserID]; user != nil {
			return activeName(user.Username, user.Usernames)
		}
	case *tg.PeerChannel:
		if channel := e.Channels[peer.ChannelID]; channel != nil {
			return activeName(channel.Username, channel.Usernames)
		}
	}
	return ""
}

func activeName(name string, others []tg.Username) string {
	for _, other := range others {
		if name == "" && other.Active {
			name = other.Username
		}
	}
	return name
}

func (c *Client) input(ctx context.Context, conn *connection, chatID int64) (tg.InputPeerClass, error) {
	switch {
	case chatID > 0:
		// Ai bot Telegram concede hash 0 per gli utenti che li hanno avviati.
		hash, _, err := c.peers.GetUserAccessHash(ctx, conn.selfID, chatID)
		return &tg.InputPeerUser{UserID: chatID, AccessHash: hash}, err
	case chatID > -channelOffset:
		return &tg.InputPeerChat{ChatID: -chatID}, nil
	}
	hash, _, err := c.peers.GetChannelAccessHash(ctx, conn.selfID, -chatID-channelOffset)
	return &tg.InputPeerChannel{ChannelID: -chatID - channelOffset, AccessHash: hash}, err
}

// ---------- Ricezione ----------

func (c *Client) message(ctx context.Context, e tg.Entities, received tg.MessageClass) {
	m, ok := received.(*tg.Message)
	if !ok || m.Out {
		return
	}
	message := bot.Message{ChatID: peerID(m.PeerID), Username: username(e, m.PeerID), ID: m.ID, Text: m.Message, File: fileOf(m)}
	if forward, ok := m.GetFwdFrom(); ok {
		switch from := forward.FromID.(type) {
		case *tg.PeerChannel:
			if channel := e.Channels[from.ChannelID]; channel != nil {
				message.ForwardedFrom = channel.Title
			}
		case *tg.PeerChat:
			if chat := e.Chats[from.ChatID]; chat != nil {
				message.ForwardedFrom = chat.Title
			}
		}
	}
	c.handler.HandleMessage(ctx, message)
}

// ---------- Invio ----------

func flood(err error) error {
	if wait, ok := tgerr.AsFloodWait(err); ok {
		return bot.FloodWait{Wait: wait}
	}
	return err
}

func randomID() int64 {
	var buffer [8]byte
	rand.Read(buffer[:])
	return int64(binary.LittleEndian.Uint64(buffer[:]))
}

func render(m bot.Outgoing) (string, []tg.MessageEntityClass, tg.ReplyMarkupClass, error) {
	var builder entity.Builder
	if err := styling.Perform(&builder, html.String(nil, m.HTML)); err != nil {
		return "", nil, nil, err
	}
	text, entities := builder.Complete()
	if len(m.Buttons) == 0 {
		return text, entities, nil, nil
	}
	keyboard := &tg.ReplyInlineMarkup{}
	for _, row := range m.Buttons {
		var buttons []tg.KeyboardInlineButton
		for _, button := range row {
			buttons = append(buttons, markup.Callback(button.Label, []byte(button.Data)))
		}
		keyboard.Rows = append(keyboard.Rows, markup.InlineButtonRow(buttons...))
	}
	return text, entities, keyboard, nil
}

// Send invia un messaggio.
func (c *Client) Send(ctx context.Context, chatID int64, m bot.Outgoing) (int, error) {
	conn, err := c.wait(ctx)
	if err != nil {
		return 0, err
	}
	text, entities, keyboard, err := render(m)
	if err != nil {
		return 0, err
	}
	peer, err := c.input(ctx, conn, chatID)
	if err != nil {
		return 0, err
	}
	request := &tg.MessagesSendMessageRequest{Peer: peer, Message: text, Entities: entities, ReplyMarkup: keyboard, NoWebpage: true, RandomID: randomID()}
	if m.ReplyTo != 0 {
		request.ReplyTo = &tg.InputReplyToMessage{ReplyToMsgID: m.ReplyTo}
	}
	id, err := unpack.MessageID(conn.api.MessagesSendMessage(ctx, request))
	if tgerr.Is(err, "REPLY_MESSAGE_ID_INVALID") {
		// Il messaggio a cui rispondere è stato eliminato.
		request.ReplyTo, request.Flags = nil, 0
		id, err = unpack.MessageID(conn.api.MessagesSendMessage(ctx, request))
	}
	return id, flood(err)
}

// Edit modifica un messaggio del bot.
func (c *Client) Edit(ctx context.Context, chatID int64, id int, m bot.Outgoing) error {
	conn, err := c.wait(ctx)
	if err != nil {
		return err
	}
	text, entities, keyboard, err := render(m)
	if err != nil {
		return err
	}
	peer, err := c.input(ctx, conn, chatID)
	if err != nil {
		return err
	}
	request := &tg.MessagesEditMessageRequest{Peer: peer, ID: id, NoWebpage: true, Entities: entities, ReplyMarkup: keyboard}
	request.SetMessage(text)
	_, err = conn.api.MessagesEditMessage(ctx, request)
	if tgerr.Is(err, "MESSAGE_NOT_MODIFIED", "MESSAGE_ID_INVALID") {
		return nil
	}
	return flood(err)
}

// Delete elimina un messaggio del bot.
func (c *Client) Delete(ctx context.Context, chatID int64, id int) error {
	conn, err := c.wait(ctx)
	if err != nil {
		return err
	}
	peer, err := c.input(ctx, conn, chatID)
	if err != nil {
		return err
	}
	if channel, ok := peer.(*tg.InputPeerChannel); ok {
		_, err = conn.api.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: channel.ChannelID, AccessHash: channel.AccessHash}, ID: []int{id},
		})
	} else {
		_, err = conn.api.MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{Revoke: true, ID: []int{id}})
	}
	return flood(err)
}

// Answer risponde alla pressione di un pulsante.
func (c *Client) Answer(ctx context.Context, queryID int64, text string) error {
	conn, err := c.wait(ctx)
	if err != nil {
		return err
	}
	request := &tg.MessagesSetBotCallbackAnswerRequest{QueryID: queryID}
	request.SetMessage(text)
	_, err = conn.api.MessagesSetBotCallbackAnswer(ctx, request)
	if tgerr.Is(err, "QUERY_ID_INVALID") { // premuto troppo tempo fa
		return nil
	}
	return flood(err)
}

// ---------- Download ----------

// errGone indica che il messaggio o il file non c'è più.
var errGone = errors.New("il messaggio con il file non c'è più su Telegram")

// Source è la sorgente dei file inviati al bot.
func (c *Client) Source() queue.Source {
	return queue.Source{Prepare: c.prepare, Attempts: 5, Retryable: func(err error) bool {
		return !errors.Is(err, errGone) && fetch.Retryable(err)
	}}
}

func (c *Client) prepare(d store.Download, part string) queue.Attempt {
	return func(ctx context.Context, progress *fetch.Progress) error {
		conn, err := c.wait(ctx)
		if err != nil {
			return err
		}
		// Il riferimento al file scade: si rilegge sempre il messaggio.
		media, err := c.media(ctx, conn, d)
		if err != nil {
			return err
		}
		invoker, err := conn.client.FileDC(ctx, media.dc)
		if err != nil {
			return err
		}
		progress.Reset()
		progress.SetTotal(media.size)
		file, err := os.Create(part)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = conn.client.DownloadVia(invoker, media.location).WithThreads(4).WithSize(media.size).
			WithRefresh(func(ctx context.Context) (tg.InputFileLocationClass, error) {
				fresh, err := c.media(ctx, conn, d)
				if err != nil {
					return nil, err
				}
				return fresh.location, nil
			}).
			WithProgress(func(done, _ int64) { progress.SetReceived(done) }).
			Parallel(ctx, file)
		if err != nil {
			return err
		}
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if info.Size() != media.size {
			return fmt.Errorf("ricevuti %d byte su %d", info.Size(), media.size)
		}
		progress.SetReceived(media.size)
		return file.Close()
	}
}

func (c *Client) media(ctx context.Context, conn *connection, d store.Download) (media, error) {
	peer, err := c.input(ctx, conn, d.ChatID)
	if err != nil {
		return media{}, err
	}
	ids := []tg.InputMessageClass{&tg.InputMessageID{ID: d.MessageID}}
	var result tg.MessagesMessagesClass
	if channel, ok := peer.(*tg.InputPeerChannel); ok {
		result, err = conn.api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: channel.ChannelID, AccessHash: channel.AccessHash}, ID: ids,
		})
	} else {
		result, err = conn.api.MessagesGetMessages(ctx, ids)
	}
	if err != nil {
		if wait, ok := tgerr.AsFloodWait(err); ok {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
			}
		}
		return media{}, err
	}
	found, ok := result.AsModified()
	if !ok {
		return media{}, errGone
	}
	for _, item := range found.GetMessages() {
		if m, ok := item.(*tg.Message); ok && m.ID == d.MessageID && peerID(m.PeerID) == d.ChatID {
			if media, ok := mediaOf(m); ok {
				return media, nil
			}
		}
	}
	return media{}, errGone
}
