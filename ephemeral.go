package main

// Disappearing messages: neither the library nor the handlers put the chat timer
// on outgoing messages, so phones flag them as sent by an old WhatsApp. The timer
// of each chat is learned from incoming events and stamped on what we send.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog/log"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Kept out of the upstream migrations so their numbering never collides on sync.
const ephemeralSchema = `CREATE TABLE IF NOT EXISTS chat_ephemeral (
	user_id TEXT NOT NULL,
	chat_jid TEXT NOT NULL,
	expiration BIGINT NOT NULL,
	setting_ts BIGINT NOT NULL,
	seen_at BIGINT NOT NULL,
	PRIMARY KEY (user_id, chat_jid)
)`

// No timestamp in seconds reaches this: above it the value is in milliseconds.
const millisFloor = 100_000_000_000

const storedSeconds = `(CASE WHEN chat_ephemeral.setting_ts > 100000000000
	THEN chat_ephemeral.setting_ts / 1000 ELSE chat_ephemeral.setting_ts END)`

const incomingSeconds = `(CASE WHEN excluded.setting_ts > 100000000000
	THEN excluded.setting_ts / 1000 ELSE excluded.setting_ts END)`

// Rows the history sync stored in milliseconds. It is the only source that uses
// the setting timestamp as the sighting time.
const ephemeralRepair = `UPDATE chat_ephemeral SET setting_ts = setting_ts / 1000, seen_at = seen_at / 1000
WHERE seen_at > 100000000000`

// An older setting never replaces a newer one. Group messages carry no setting
// timestamp, so then the most recent sighting wins.
const ephemeralUpsert = `INSERT INTO chat_ephemeral (user_id, chat_jid, expiration, setting_ts, seen_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (user_id, chat_jid) DO UPDATE SET
	expiration = excluded.expiration,
	setting_ts = CASE WHEN excluded.setting_ts = 0 AND excluded.expiration = chat_ephemeral.expiration
		THEN chat_ephemeral.setting_ts ELSE excluded.setting_ts END,
	seen_at = excluded.seen_at
WHERE CASE WHEN excluded.setting_ts > 0 AND chat_ephemeral.setting_ts > 0 AND ` + incomingSeconds + ` <> ` + storedSeconds + `
	THEN ` + incomingSeconds + ` > ` + storedSeconds + `
	ELSE excluded.seen_at >= chat_ephemeral.seen_at END`

const groupInfoTimeout = 10 * time.Second

// Set once at startup. While nil the feature is off.
var ephemeralDB *sqlx.DB

type ephemeralSetting struct {
	Expiration uint32 `db:"expiration"`
	SettingTS  int64  `db:"setting_ts"`
}

type groupInfoSource interface {
	GetGroupInfo(context.Context, types.JID) (*types.GroupInfo, error)
}

func initEphemeral(db *sqlx.DB) error {
	if _, err := db.Exec(ephemeralSchema); err != nil {
		return fmt.Errorf("failed to create chat_ephemeral: %w", err)
	}
	if _, err := db.Exec(ephemeralRepair); err != nil {
		return fmt.Errorf("failed to fix chat_ephemeral timestamps: %w", err)
	}
	ephemeralDB = db
	return nil
}

func ephemeralSources(client any) (store.LIDStore, groupInfoSource) {
	cli, ok := client.(*whatsmeow.Client)
	if !ok || cli == nil {
		return nil, nil
	}
	if cli.Store == nil {
		return nil, cli
	}
	return cli.Store.LIDs, cli
}

// ephemeralChats returns the address a chat is stored under (the LID when known)
// and its other address, so a send to a phone number finds what a LID event stored.
func ephemeralChats(ctx context.Context, lids store.LIDStore, jid types.JID) (key, other string, ok bool) {
	jid = jid.ToNonAD()
	var alt types.JID
	var err error
	switch jid.Server {
	case types.GroupServer:
	case types.DefaultUserServer:
		if lids != nil {
			alt, err = lids.GetLIDForPN(ctx, jid)
		}
	case types.HiddenUserServer:
		if lids != nil {
			alt, err = lids.GetPNForLID(ctx, jid)
		}
	default:
		return "", "", false
	}
	if err != nil {
		log.Warn().Err(err).Str("chat", jid.String()).Msg("Could not resolve the other address of the chat")
	}
	switch {
	case err != nil || alt.IsEmpty():
		return jid.String(), jid.String(), true
	case jid.Server == types.DefaultUserServer:
		return alt.ToNonAD().String(), jid.String(), true
	default:
		return jid.String(), alt.ToNonAD().String(), true
	}
}

// contentContext returns the ContextInfo of the message's own content, looking
// through wrappers but never into quoted messages. It is nil when the content
// type has none, or when it is unset and create is false.
func contentContext(msg *waE2E.Message, create bool) (info *waE2E.ContextInfo) {
	msg.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
			return true
		}
		content := v.Message()
		if wrapper, ok := content.Interface().(*waE2E.FutureProofMessage); ok {
			if wrapper.Message != nil {
				info = contentContext(wrapper.Message, create)
			}
		} else if field := content.Descriptor().Fields().ByName("contextInfo"); field != nil && (create || content.Has(field)) {
			info, _ = content.Mutable(field).Message().Interface().(*waE2E.ContextInfo)
		}
		return info == nil
	})
	return info
}

// setExpiration stamps the chat timer on the message, unless the caller set one.
func setExpiration(msg *waE2E.Message, setting ephemeralSetting) {
	// Plain text has nowhere to carry the timer.
	if msg.Conversation != nil && msg.ExtendedTextMessage == nil {
		msg.ExtendedTextMessage = &waE2E.ExtendedTextMessage{Text: msg.Conversation}
		msg.Conversation = nil
	}
	info := contentContext(msg, true)
	if info == nil || info.Expiration != nil {
		return
	}
	info.Expiration = proto.Uint32(setting.Expiration)
	if setting.SettingTS > 0 {
		info.EphemeralSettingTimestamp = proto.Int64(setting.SettingTS)
	}
}

func applyEphemeral(ctx context.Context, userID string, client any, to types.JID, msg *waE2E.Message) {
	lids, groups := ephemeralSources(client)
	stampEphemeral(ctx, userID, lids, groups, to, msg)
}

func stampEphemeral(ctx context.Context, userID string, lids store.LIDStore, groups groupInfoSource, to types.JID, msg *waE2E.Message) {
	if ephemeralDB == nil || msg == nil {
		return
	}
	key, other, ok := ephemeralChats(ctx, lids, to)
	if !ok {
		return
	}
	var setting ephemeralSetting
	err := ephemeralDB.GetContext(ctx, &setting, ephemeralDB.Rebind(
		`SELECT expiration, setting_ts FROM chat_ephemeral WHERE user_id = ? AND chat_jid IN (?, ?) ORDER BY seen_at DESC LIMIT 1`),
		userID, key, other)
	// A group can be asked for its timer; a private chat cannot.
	if errors.Is(err, sql.ErrNoRows) && to.Server == types.GroupServer && groups != nil {
		setting, err = fetchGroupEphemeral(ctx, userID, groups, to)
	}
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Warn().Err(err).Str("chat", to.String()).Msg("Sending without the disappearing timer")
		}
		return
	}
	if setting.Expiration > 0 {
		setExpiration(msg, setting)
	}
}

func fetchGroupEphemeral(ctx context.Context, userID string, groups groupInfoSource, to types.JID) (ephemeralSetting, error) {
	ctx, cancel := context.WithTimeout(ctx, groupInfoTimeout)
	defer cancel()
	info, err := groups.GetGroupInfo(ctx, to)
	if err != nil {
		return ephemeralSetting{}, err
	}
	setting := ephemeralSetting{Expiration: groupExpiration(info.GroupEphemeral)}
	saveEphemeral(userID, nil, to, setting.Expiration, 0, time.Now())
	return setting, nil
}

func groupExpiration(group types.GroupEphemeral) uint32 {
	if !group.IsEphemeral {
		return 0
	}
	return group.DisappearingTimer
}

func saveEphemeral(userID string, lids store.LIDStore, chat types.JID, expiration uint32, settingTS int64, seen time.Time) {
	if ephemeralDB == nil {
		return
	}
	key, _, ok := ephemeralChats(context.Background(), lids, chat)
	if !ok {
		return
	}
	_, err := ephemeralDB.Exec(ephemeralDB.Rebind(ephemeralUpsert), userID, key, int64(expiration), settingTS, seen.Unix())
	if err != nil {
		log.Warn().Err(err).Str("chat", key).Msg("Could not save the disappearing timer")
	}
}

// captureEphemeral keeps the chat timers up to date from incoming events.
func captureEphemeral(userID string, client any, rawEvt any) {
	if ephemeralDB == nil {
		return
	}
	lids, _ := ephemeralSources(client)
	switch evt := rawEvt.(type) {
	case *events.Message:
		if evt.Message == nil {
			return
		}
		change := evt.Message.GetProtocolMessage()
		switch change.GetType() {
		// A change of the timer, or the other side's phone answering that ours was wrong.
		case waE2E.ProtocolMessage_EPHEMERAL_SETTING, waE2E.ProtocolMessage_EPHEMERAL_SYNC_RESPONSE:
			settingTS := change.GetEphemeralSettingTimestamp()
			if settingTS == 0 && change.GetType() == waE2E.ProtocolMessage_EPHEMERAL_SETTING {
				settingTS = evt.Info.Timestamp.Unix()
			}
			saveEphemeral(userID, lids, evt.Info.Chat, change.GetEphemeralExpiration(), settingTS, evt.Info.Timestamp)
		default:
			if info := contentContext(evt.Message, false); info != nil && info.Expiration != nil {
				saveEphemeral(userID, lids, evt.Info.Chat, info.GetExpiration(), info.GetEphemeralSettingTimestamp(), evt.Info.Timestamp)
			}
		}
	case *events.GroupInfo:
		if evt.Ephemeral != nil {
			saveEphemeral(userID, lids, evt.JID, groupExpiration(*evt.Ephemeral), 0, evt.Timestamp)
		}
	case *events.JoinedGroup:
		saveEphemeral(userID, lids, evt.JID, groupExpiration(evt.GroupEphemeral), 0, time.Now())
	case *events.HistorySync:
		for _, conv := range evt.Data.GetConversations() {
			if conv.EphemeralExpiration == nil {
				continue
			}
			chat, err := types.ParseJID(conv.GetID())
			if err != nil {
				continue
			}
			// The history sync gives milliseconds, unlike the messages.
			settingTS := conv.GetEphemeralSettingTimestamp()
			if settingTS > millisFloor {
				settingTS /= 1000
			}
			seen := settingTS
			if seen == 0 {
				seen = int64(conv.GetConversationTimestamp())
			}
			saveEphemeral(userID, lids, chat, conv.GetEphemeralExpiration(), settingTS, time.Unix(seen, 0))
		}
	}
}
