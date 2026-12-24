package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// setNonJIDMentions carries the native "@all" of a group, written in the text.
func setNonJIDMentions(msg *waE2E.Message, count *uint32) {
	if count == nil || *count == 0 {
		return
	}
	if info := contentContext(msg, true); info != nil {
		info.NonJIDMentions = proto.Uint32(*count)
	}
}

type viewOnceKey struct{}

func viewOnce(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r.WithContext(context.WithValue(r.Context(), viewOnceKey{}, true)))
	}
}

// asViewOnce wraps the media when the route asked for view-once. The recipient
// only treats it as such with the meta node next to the wrapper.
func asViewOnce(ctx context.Context, msg *waE2E.Message, extra whatsmeow.SendRequestExtra) (*waE2E.Message, whatsmeow.SendRequestExtra) {
	if on, _ := ctx.Value(viewOnceKey{}).(bool); !on {
		return msg, extra
	}
	inner := &waE2E.FutureProofMessage{Message: msg}
	var wrapped *waE2E.Message
	switch {
	case msg.ImageMessage != nil:
		msg.ImageMessage.ViewOnce = proto.Bool(true)
		wrapped = &waE2E.Message{ViewOnceMessageV2: inner}
	case msg.VideoMessage != nil:
		msg.VideoMessage.ViewOnce = proto.Bool(true)
		wrapped = &waE2E.Message{ViewOnceMessageV2: inner}
	case msg.AudioMessage != nil:
		msg.AudioMessage.ViewOnce = proto.Bool(true)
		wrapped = &waE2E.Message{ViewOnceMessageV2Extension: inner}
	default:
		return msg, extra
	}
	extra.AdditionalNodes = &[]waBinary.Node{{Tag: "meta", Attrs: waBinary.Attrs{"view_once": "true"}}}
	return wrapped, extra
}

const (
	stickerSoundMaxBytes   = 1 << 20
	stickerSoundMaxSeconds = 30
)

// stickerSound uploads the audio played with a sticker, converted to Ogg/Opus.
func stickerSound(ctx context.Context, client *whatsmeow.Client, data string) (*waE2E.StickerMessage_AudioMessage, error) {
	if !strings.HasPrefix(data, "data:audio/") && !isHTTPURL(data) {
		return nil, errors.New("sticker audio must be base64 (data:audio/) or a valid HTTP URL")
	}
	media, err := readOutgoingMedia(ctx, data, fetchAudioMaxBytes)
	if err != nil {
		return nil, errors.New("could not read sticker audio")
	}
	defer media.Close()
	prepared, err := prepareOutgoingAudio(ctx, media, true, true)
	if err != nil {
		return nil, err
	}
	if prepared.Media != nil {
		defer prepared.Media.Close()
		media = prepared.Media
	}
	if media.Size > stickerSoundMaxBytes || prepared.Seconds > stickerSoundMaxSeconds {
		return nil, fmt.Errorf("sticker audio is limited to %d seconds and %d bytes", stickerSoundMaxSeconds, stickerSoundMaxBytes)
	}
	uploaded, err := uploadMedia(ctx, client, media, whatsmeow.MediaAudio)
	if err != nil {
		return nil, fmt.Errorf("failed to upload sticker audio: %w", err)
	}
	return &waE2E.StickerMessage_AudioMessage{AudioMessage: &waE2E.AudioMessage{
		URL:               proto.String(uploaded.URL),
		DirectPath:        proto.String(uploaded.DirectPath),
		MediaKey:          uploaded.MediaKey,
		Mimetype:          proto.String(voiceMime),
		FileEncSHA256:     uploaded.FileEncSHA256,
		FileSHA256:        uploaded.FileSHA256,
		FileLength:        proto.Uint64(uint64(media.Size)),
		Seconds:           proto.Uint32(prepared.Seconds),
		MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
	}}, nil
}

// withSound wraps a sticker that has audio, as the apps expect to receive it.
func withSound(msg *waE2E.Message) *waE2E.Message {
	if msg.GetStickerMessage().GetAudio() == nil {
		return msg
	}
	return &waE2E.Message{AudioStickerMessage: &waE2E.FutureProofMessage{Message: msg}}
}
