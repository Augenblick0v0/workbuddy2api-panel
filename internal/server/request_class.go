package server

import (
	"encoding/json"
	"errors"
)

type requestClass struct {
	Bytes       int64
	HasImage    bool
	RequireHigh bool
}

// A message's content may be text, null (tool calls) or a list of parts.
// Decode just the discriminator, never copying or decoding image payloads.
type imageContent bool

func (c *imageContent) UnmarshalJSON(data []byte) error {
	if data[0] == '"' || data[0] == 'n' {
		return nil
	}
	var parts []struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &parts); err != nil {
		return err
	}
	for _, part := range parts {
		switch part.Type {
		case "image_url", "input_image", "image":
			*c = true
		case "":
			return errors.New("missing content part type")
		}
	}
	return nil
}

// Classify the original chat envelope once, before rewriting or compression.
func classifyChat(body []byte, threshold int64) (requestClass, error) {
	var in struct {
		Messages []struct {
			Content imageContent `json:"content"`
		} `json:"messages"`
	}
	out := requestClass{Bytes: int64(len(body))}
	if err := json.Unmarshal(body, &in); err != nil {
		return out, err
	}
	for _, m := range in.Messages {
		if m.Content {
			out.HasImage = true
			break
		}
	}
	out.RequireHigh = out.HasImage || out.Bytes > threshold
	return out, nil
}
