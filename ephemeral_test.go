package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

var (
	ephPN    = types.NewJID("5511999990000", types.DefaultUserServer)
	ephLID   = types.NewJID("123456789", types.HiddenUserServer)
	ephGroup = types.NewJID("120363000000000001", types.GroupServer)
)

const ephUser = "user1"

type ephLIDs struct{ store.LIDStore }

func (ephLIDs) GetLIDForPN(_ context.Context, pn types.JID) (types.JID, error) {
	if pn == ephPN {
		return ephLID, nil
	}
	return types.EmptyJID, nil
}

func (ephLIDs) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	if lid == ephLID {
		return ephPN, nil
	}
	return types.EmptyJID, nil
}

type ephGroups struct {
	calls int
	timer uint32
}

func (g *ephGroups) GetGroupInfo(context.Context, types.JID) (*types.GroupInfo, error) {
	g.calls++
	return &types.GroupInfo{GroupEphemeral: types.GroupEphemeral{IsEphemeral: g.timer > 0, DisappearingTimer: g.timer}}, nil
}

type ephSender struct{ sent *waE2E.Message }

func (*ephSender) IsConnected() bool                    { return true }
func (*ephSender) ConnectContext(context.Context) error { return nil }
func (s *ephSender) SendMessage(_ context.Context, _ types.JID, message *waE2E.Message, _ ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	s.sent = message
	return whatsmeow.SendResponse{}, nil
}

// Runs on SQLite and, when a test database is given, on PostgreSQL too.
func withEphemeralDB(t *testing.T, run func(t *testing.T)) {
	// Registered right after opening, so it runs after any other cleanup.
	closeLast := func(t *testing.T, db *sqlx.DB) {
		t.Cleanup(func() { ephemeralDB = nil; db.Close() })
	}
	start := func(t *testing.T, db *sqlx.DB) {
		if err := initEphemeral(db); err != nil {
			t.Fatal(err)
		}
		if err := initEphemeral(db); err != nil {
			t.Fatal("second start:", err)
		}
		run(t)
	}
	t.Run("sqlite", func(t *testing.T) {
		db, err := sqlx.Open("sqlite", filepath.Join(t.TempDir(), "ephemeral.db"))
		if err != nil {
			t.Fatal(err)
		}
		closeLast(t, db)
		start(t, db)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("WUZAPI_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("set WUZAPI_TEST_POSTGRES_DSN to run on PostgreSQL")
		}
		db, err := sqlx.Connect("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		closeLast(t, db)
		db.SetMaxOpenConns(1)
		id, err := GenerateRandomID()
		if err != nil {
			t.Fatal(err)
		}
		schema := "ephemeral_test_" + id
		if _, err := db.Exec("CREATE SCHEMA " + schema + "; SET search_path TO " + schema); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
				t.Error(err)
			}
		})
		start(t, db)
	})
}

func ephMessage(chat types.JID, at int64, msg *waE2E.Message) *events.Message {
	return &events.Message{
		Info:    types.MessageInfo{MessageSource: types.MessageSource{Chat: chat}, Timestamp: time.Unix(at, 0)},
		Message: msg,
	}
}

func ephText(expiration uint32, settingTS int64) *waE2E.Message {
	info := &waE2E.ContextInfo{Expiration: proto.Uint32(expiration)}
	if settingTS > 0 {
		info.EphemeralSettingTimestamp = proto.Int64(settingTS)
	}
	return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("oi"), ContextInfo: info}}
}

// What a text to the chat goes out with: timer and setting timestamp.
func ephSent(t *testing.T, to types.JID) (uint32, int64) {
	t.Helper()
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("x")}}
	stampEphemeral(context.Background(), ephUser, ephLIDs{}, nil, to, msg)
	info := msg.ExtendedTextMessage.ContextInfo
	return info.GetExpiration(), info.GetEphemeralSettingTimestamp()
}

func ephExpect(t *testing.T, to types.JID, expiration uint32, settingTS int64) {
	t.Helper()
	if gotExpiration, gotTS := ephSent(t, to); gotExpiration != expiration || gotTS != settingTS {
		t.Fatalf("sent with %d/%d, want %d/%d", gotExpiration, gotTS, expiration, settingTS)
	}
}

func TestEphemeralStampsContentTypes(t *testing.T) {
	setting := ephemeralSetting{Expiration: 86400, SettingTS: 100}
	quoted := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("q"), ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(5)},
	}}
	wrap := func(m *waE2E.Message) *waE2E.FutureProofMessage { return &waE2E.FutureProofMessage{Message: m} }
	for name, msg := range map[string]*waE2E.Message{
		"plain text": {Conversation: proto.String("oi")},
		"reply": {ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("oi"), ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("A"), QuotedMessage: quoted},
		}},
		"image":    {ImageMessage: &waE2E.ImageMessage{}},
		"video":    {VideoMessage: &waE2E.VideoMessage{}},
		"audio":    {AudioMessage: &waE2E.AudioMessage{}},
		"document": {DocumentMessage: &waE2E.DocumentMessage{}},
		"sticker":  {StickerMessage: &waE2E.StickerMessage{}},
		"contact":  {ContactMessage: &waE2E.ContactMessage{}},
		"location": {LocationMessage: &waE2E.LocationMessage{}},
		"poll":     {PollCreationMessageV3: &waE2E.PollCreationMessage{}, MessageContextInfo: &waE2E.MessageContextInfo{}},
		"event":    {EventMessage: &waE2E.EventMessage{}},
		"list":     {DocumentWithCaptionMessage: wrap(&waE2E.Message{ListMessage: &waE2E.ListMessage{}})},
		"buttons":  {ViewOnceMessage: wrap(&waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{}})},
	} {
		t.Run(name, func(t *testing.T) {
			setExpiration(msg, setting)
			info := contentContext(msg, false)
			if info.GetExpiration() != 86400 || info.GetEphemeralSettingTimestamp() != 100 {
				t.Fatalf("not stamped: %v", msg)
			}
			if msg.Conversation != nil {
				t.Fatal("plain text kept without timer")
			}
		})
	}
	if quoted.ExtendedTextMessage.ContextInfo.GetExpiration() != 5 {
		t.Fatal("quoted message changed")
	}

	untouched := map[string]*waE2E.Message{
		"reaction": {ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")}},
		"revoke":   {ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_REVOKE.Enum()}},
		"edit": (&whatsmeow.Client{}).BuildEdit(ephPN, "A",
			&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("novo")}}),
		"pin":    {PinInChatMessage: &waE2E.PinInChatMessage{}},
		"caller": ephText(3600, 0),
	}
	for name, msg := range untouched {
		t.Run(name, func(t *testing.T) {
			before := proto.Clone(msg)
			setExpiration(msg, setting)
			if !proto.Equal(before, msg) {
				t.Fatalf("changed: %v", msg)
			}
		})
	}
}

func TestEphemeralLearnsAndSends(t *testing.T) {
	withEphemeralDB(t, func(t *testing.T) {
		capture := func(evt any) { captureEphemeral(ephUser, nil, evt) }
		ephExpect(t, ephPN, 0, 0)

		// Learned under the LID, sent to the phone number.
		capture(ephMessage(ephLID, 1000, ephText(7776000, 500)))
		ephExpect(t, ephPN, 7776000, 500)
		ephExpect(t, ephLID, 7776000, 500)

		// No timer on the message, or only on the quoted one: nothing changes.
		capture(ephMessage(ephLID, 1001, &waE2E.Message{Conversation: proto.String("oi")}))
		capture(ephMessage(ephLID, 1002, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			ContextInfo: &waE2E.ContextInfo{QuotedMessage: ephText(1, 9999)},
		}}))
		ephExpect(t, ephPN, 7776000, 500)

		// An older setting arriving late is ignored.
		capture(ephMessage(ephLID, 1003, ephText(86400, 400)))
		ephExpect(t, ephPN, 7776000, 500)

		// Same timer without its timestamp keeps the known one.
		capture(ephMessage(ephLID, 1004, ephText(7776000, 0)))
		ephExpect(t, ephPN, 7776000, 500)

		// Timer changed in the chat, then turned off.
		change := func(at int64, expiration uint32) *events.Message {
			return ephMessage(ephLID, at, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
				Type: waE2E.ProtocolMessage_EPHEMERAL_SETTING.Enum(), EphemeralExpiration: proto.Uint32(expiration),
			}})
		}
		capture(change(2000, 604800))
		ephExpect(t, ephPN, 604800, 2000)
		capture(change(3000, 0))
		ephExpect(t, ephPN, 0, 0)

		// Another user of the same API knows nothing about this chat.
		capture(ephMessage(ephLID, 4000, ephText(86400, 4000)))
		msg := &waE2E.Message{Conversation: proto.String("x")}
		stampEphemeral(context.Background(), "user2", ephLIDs{}, nil, ephPN, msg)
		if msg.Conversation == nil {
			t.Fatal("timer leaked between users")
		}

		// The wrapper every send goes through.
		sender := &ephSender{}
		if _, err := sendMessageWithRecovery(ephUser, sender, context.Background(), ephLID,
			&waE2E.Message{Conversation: proto.String("x")}); err != nil {
			t.Fatal(err)
		}
		if contentContext(sender.sent, false).GetExpiration() != 86400 {
			t.Fatalf("sent without timer: %v", sender.sent)
		}
	})
}

func TestEphemeralGroups(t *testing.T) {
	withEphemeralDB(t, func(t *testing.T) {
		groups := &ephGroups{timer: 86400}
		send := func() uint32 {
			msg := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
			stampEphemeral(context.Background(), ephUser, nil, groups, ephGroup, msg)
			return msg.ImageMessage.ContextInfo.GetExpiration()
		}
		if send() != 86400 || send() != 86400 || groups.calls != 1 {
			t.Fatalf("unknown group must be asked once, asked %d times", groups.calls)
		}

		captureEphemeral(ephUser, nil, &events.GroupInfo{
			JID: ephGroup, Timestamp: time.Now().Add(time.Minute),
			Ephemeral: &types.GroupEphemeral{IsEphemeral: true, DisappearingTimer: 604800},
		})
		ephExpect(t, ephGroup, 604800, 0)

		captureEphemeral(ephUser, nil, &events.GroupInfo{
			JID: ephGroup, Timestamp: time.Now().Add(2 * time.Minute), Ephemeral: &types.GroupEphemeral{},
		})
		if send() != 0 || groups.calls != 1 {
			t.Fatal("timer turned off must be remembered")
		}

		other := types.NewJID("120363000000000002", types.GroupServer)
		captureEphemeral(ephUser, nil, &events.JoinedGroup{GroupInfo: types.GroupInfo{
			JID: other, GroupEphemeral: types.GroupEphemeral{IsEphemeral: true, DisappearingTimer: 86400},
		}})
		ephExpect(t, other, 86400, 0)
	})
}

// The other side's phone answers a message sent without the right timer.
func TestEphemeralSyncResponse(t *testing.T) {
	withEphemeralDB(t, func(t *testing.T) {
		answer := func(at int64, expiration uint32, settingTS int64) {
			captureEphemeral(ephUser, nil, ephMessage(ephPN, at, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
				Type:                      waE2E.ProtocolMessage_EPHEMERAL_SYNC_RESPONSE.Enum(),
				EphemeralExpiration:       proto.Uint32(expiration),
				EphemeralSettingTimestamp: proto.Int64(settingTS),
			}}))
		}
		answer(5000, 7776000, 600)
		ephExpect(t, ephPN, 7776000, 600)
		answer(6000, 0, 0)
		ephExpect(t, ephPN, 0, 0)
	})
}

func TestEphemeralHistorySync(t *testing.T) {
	withEphemeralDB(t, func(t *testing.T) {
		captureEphemeral(ephUser, nil, ephMessage(ephGroup, 9000, ephText(86400, 0)))
		captureEphemeral(ephUser, nil, &events.HistorySync{Data: &waHistorySync.HistorySync{
			Conversations: []*waHistorySync.Conversation{
				{ID: proto.String(ephPN.String()), EphemeralExpiration: proto.Uint32(7776000), EphemeralSettingTimestamp: proto.Int64(700)},
				{ID: proto.String(ephGroup.String()), EphemeralExpiration: proto.Uint32(604800), ConversationTimestamp: proto.Uint64(8000)},
			},
		}})
		ephExpect(t, ephPN, 7776000, 700)
		// History older than what was seen live does not override it.
		ephExpect(t, ephGroup, 86400, 0)
	})
}

// The history sync gives the setting timestamp in milliseconds, messages in seconds.
func TestEphemeralMilliseconds(t *testing.T) {
	withEphemeralDB(t, func(t *testing.T) {
		history := func(ts int64) {
			captureEphemeral(ephUser, nil, &events.HistorySync{Data: &waHistorySync.HistorySync{
				Conversations: []*waHistorySync.Conversation{
					{ID: proto.String(ephPN.String()), EphemeralExpiration: proto.Uint32(7776000), EphemeralSettingTimestamp: proto.Int64(ts)},
				},
			}})
		}
		history(1795810381000)
		ephExpect(t, ephPN, 7776000, 1795810381)

		// A later change in the chat is not held back.
		captureEphemeral(ephUser, nil, ephMessage(ephPN, 1797000000, ephText(86400, 1797000000)))
		ephExpect(t, ephPN, 86400, 1797000000)

		// Some phones send milliseconds: echoed as received, compared in seconds.
		captureEphemeral(ephUser, nil, ephMessage(ephPN, 1797700000, ephText(7776000, 1797668771784)))
		ephExpect(t, ephPN, 7776000, 1797668771784)
		captureEphemeral(ephUser, nil, ephMessage(ephPN, 1797800000, ephText(604800, 1797000000)))
		ephExpect(t, ephPN, 7776000, 1797668771784)
		captureEphemeral(ephUser, nil, ephMessage(ephPN, 1797900000, ephText(604800, 1797900000)))
		ephExpect(t, ephPN, 604800, 1797900000)
	})
}

// Rows written before the conversion are fixed at startup.
func TestEphemeralRepairsStoredMilliseconds(t *testing.T) {
	withEphemeralDB(t, func(t *testing.T) {
		insert := func(chat types.JID, settingTS, seen int64) {
			if _, err := ephemeralDB.Exec(ephemeralDB.Rebind(
				`INSERT INTO chat_ephemeral (user_id, chat_jid, expiration, setting_ts, seen_at) VALUES (?, ?, 7776000, ?, ?)`),
				ephUser, chat.String(), settingTS, seen); err != nil {
				t.Fatal(err)
			}
		}
		insert(ephPN, 1795810381000, 1795810381000)
		insert(ephGroup, 1797668771784, 1797700000)
		if err := initEphemeral(ephemeralDB); err != nil {
			t.Fatal(err)
		}
		ephExpect(t, ephPN, 7776000, 1795810381)
		ephExpect(t, ephGroup, 7776000, 1797668771784)
	})
}
