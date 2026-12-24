package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/vincent-petithory/dataurl"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/types"
)

// WhatsApp cuts longer profile names.
const profileNameLimit = 25

func profileName(value string) (string, error) {
	name := strings.TrimSpace(value)
	if name == "" {
		return "", errors.New("missing Name in Payload")
	}
	if utf8.RuneCountInString(name) > profileNameLimit {
		return "", fmt.Errorf("name is longer than %d characters", profileNameLimit)
	}
	return name, nil
}

func profilePhoto(value string) ([]byte, error) {
	if !strings.HasPrefix(value, "data:image/") {
		return nil, errors.New("image data should start with \"data:image/\"")
	}
	decoded, err := dataurl.DecodeString(value)
	if err != nil {
		return nil, errors.New("could not decode base64 encoded data from payload")
	}
	data := decoded.Data
	if len(data) < 3 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return nil, errors.New("image must be in JPEG format")
	}
	return data, nil
}

func (s *server) profileClient(w http.ResponseWriter, r *http.Request) *whatsmeow.Client {
	client := clientManager.GetWhatsmeowClient(r.Context().Value("userinfo").(Values).Get("Id"))
	if client == nil || client.Store.ID == nil {
		s.Respond(w, r, http.StatusInternalServerError, errors.New("no session"))
		return nil
	}
	return client
}

// GetProfile returns the name shown to contacts; a business account has a verified one.
func (s *server) GetProfile() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		client := s.profileClient(w, r)
		if client == nil {
			return
		}
		body, err := json.Marshal(map[string]string{
			"name":     client.Store.PushName,
			"business": client.Store.BusinessName,
		})
		if err != nil {
			s.Respond(w, r, http.StatusInternalServerError, err)
			return
		}
		s.Respond(w, r, http.StatusOK, string(body))
	}
}

func (s *server) SetProfileName() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Name string }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			s.Respond(w, r, http.StatusBadRequest, errors.New("could not decode Payload"))
			return
		}
		name, err := profileName(request.Name)
		if err != nil {
			s.Respond(w, r, http.StatusBadRequest, err)
			return
		}
		client := s.profileClient(w, r)
		if client == nil {
			return
		}
		if err = client.SendAppState(r.Context(), appstate.BuildSettingPushName(name)); err != nil {
			s.Respond(w, r, http.StatusInternalServerError, fmt.Errorf("error updating profile name: %w", err))
			return
		}
		s.Respond(w, r, http.StatusOK, `{"Details":"Profile name updated"}`)
	}
}

// SetProfilePhoto with an empty JID changes the photo of the account itself.
func (s *server) SetProfilePhoto(remove bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var photo []byte
		if !remove {
			var request struct{ Image string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				s.Respond(w, r, http.StatusBadRequest, errors.New("could not decode Payload"))
				return
			}
			var err error
			if photo, err = profilePhoto(request.Image); err != nil {
				s.Respond(w, r, http.StatusBadRequest, err)
				return
			}
		}
		client := s.profileClient(w, r)
		if client == nil {
			return
		}
		id, err := client.SetGroupPhoto(r.Context(), types.EmptyJID, photo)
		if err != nil {
			s.Respond(w, r, http.StatusInternalServerError, fmt.Errorf("failed to set profile photo: %w", err))
			return
		}
		body, err := json.Marshal(map[string]string{"PictureID": id})
		if err != nil {
			s.Respond(w, r, http.StatusInternalServerError, err)
			return
		}
		s.Respond(w, r, http.StatusOK, string(body))
	}
}
