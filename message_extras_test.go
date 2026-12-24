package main

import (
	"context"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestSetNonJIDMentions(t *testing.T) {
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("@all oi")}}
	setNonJIDMentions(msg, nil)
	if msg.ExtendedTextMessage.ContextInfo != nil {
		t.Fatal("no context expected without the flag")
	}
	setNonJIDMentions(msg, proto.Uint32(1))
	if msg.ExtendedTextMessage.GetContextInfo().GetNonJIDMentions() != 1 {
		t.Fatal("flag not set")
	}
}

func TestAsViewOnce(t *testing.T) {
	plain := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}
	out, extra := asViewOnce(context.Background(), plain, whatsmeow.SendRequestExtra{ID: "A"})
	if out != plain || extra.AdditionalNodes != nil {
		t.Fatal("untouched without the route flag")
	}
	ctx := context.WithValue(context.Background(), viewOnceKey{}, true)
	for _, msg := range []*waE2E.Message{
		{ImageMessage: &waE2E.ImageMessage{}},
		{VideoMessage: &waE2E.VideoMessage{}},
		{AudioMessage: &waE2E.AudioMessage{}},
	} {
		out, extra := asViewOnce(ctx, msg, whatsmeow.SendRequestExtra{ID: "A"})
		inner := out.GetViewOnceMessageV2().GetMessage()
		if msg.AudioMessage != nil {
			inner = out.GetViewOnceMessageV2Extension().GetMessage()
		}
		if inner != msg || extra.ID != "A" || extra.AdditionalNodes == nil || (*extra.AdditionalNodes)[0].Attrs["view_once"] != "true" {
			t.Fatalf("not wrapped: %v", out)
		}
	}
}

func TestWithSound(t *testing.T) {
	msg := &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}
	if withSound(msg) != msg {
		t.Fatal("mute sticker is sent as is")
	}
	msg.StickerMessage.Audio = &waE2E.StickerMessage_AudioMessage{AudioMessage: &waE2E.AudioMessage{}}
	if withSound(msg).GetAudioStickerMessage().GetMessage() != msg {
		t.Fatal("sound sticker must be wrapped")
	}
}
