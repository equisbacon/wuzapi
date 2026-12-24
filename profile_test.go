package main

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestProfileName(t *testing.T) {
	if name, err := profileName("  Loja da Ana "); err != nil || name != "Loja da Ana" {
		t.Fatalf("unexpected name %q, %v", name, err)
	}
	if _, err := profileName(strings.Repeat("ç", profileNameLimit)); err != nil {
		t.Fatalf("limit counts characters, not bytes: %v", err)
	}
	for _, value := range []string{"", "   ", strings.Repeat("a", profileNameLimit+1)} {
		if _, err := profileName(value); err == nil {
			t.Fatalf("accepted invalid name %q", value)
		}
	}
}

func TestProfilePhoto(t *testing.T) {
	url := func(mime string, data []byte) string {
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
	}
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0}
	if data, err := profilePhoto(url("image/jpeg", jpeg)); err != nil || len(data) != len(jpeg) {
		t.Fatalf("rejected a JPEG: %v", err)
	}
	for _, value := range []string{"", "data:text/plain;base64,aGk=", url("image/png", []byte{0x89, 'P', 'N', 'G'})} {
		if _, err := profilePhoto(value); err == nil {
			t.Fatalf("accepted invalid photo %q", value)
		}
	}
}
