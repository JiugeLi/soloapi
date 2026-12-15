package protocol

import (
	"errors"
	"fmt"
	"strings"
)

const pdfDataPrefix = "data:application/pdf;base64,"

// ErrUnsupportedInput indicates that changing wire protocols would discard input.
var ErrUnsupportedInput = errors.New("upstream protocol cannot preserve input")

func unsupported(field string) error { return fmt.Errorf("%w: %s", ErrUnsupportedInput, field) }

// ValidateRequestTranslation checks whether a route can carry the requested thinking settings and content.
func ValidateRequestTranslation(src, dst Protocol, raw map[string]any) error {
	if src == dst {
		return nil
	}
	for _, field := range []string{"thinking", "output_config", "reasoning_content", "enable_thinking", "thinking_budget"} {
		if _, ok := raw[field]; ok {
			return unsupported(field)
		}
	}
	if _, ok := raw["reasoning_effort"]; ok && (src != ProtocolOpenAIChat || dst != ProtocolOpenAIResponses) {
		return unsupported("reasoning_effort")
	}
	if r, ok := raw["reasoning"]; ok {
		settings, valid := r.(map[string]any)
		if !valid || src != ProtocolOpenAIResponses || dst != ProtocolOpenAIChat || len(settings) != 1 || asString(settings["effort"]) == "" {
			return unsupported("reasoning")
		}
	}
	key := "messages"
	if src == ProtocolOpenAIResponses {
		key = "input"
	}
	messages, _ := raw[key].([]any)
	for _, item := range messages {
		msg, _ := item.(map[string]any)
		if src == ProtocolOpenAIResponses {
			switch asString(msg["type"]) {
			case "", "message", "function_call", "function_call_output":
			default:
				return unsupported("input item " + asString(msg["type"]))
			}
		}
		for _, field := range []string{"reasoning_content", "audio"} {
			if _, ok := msg[field]; ok {
				return unsupported(field)
			}
		}
		role := asString(msg["role"])
		if role == "" && src == ProtocolOpenAIResponses {
			role = "user"
		}
		blocks, _ := msg["content"].([]any)
		for _, item := range blocks {
			b, _ := item.(map[string]any)
			if err := validateContentBlock(src, dst, role, b); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateContentBlock(src, dst Protocol, role string, b map[string]any) error {
	kind := asString(b["type"])
	switch kind {
	case "text", "input_text", "output_text":
		return nil
	case "tool_use":
		if src == ProtocolAnthropicMessages {
			return nil
		}
	case "tool_result":
		if src == ProtocolAnthropicMessages {
			parts, _ := b["content"].([]any)
			for _, part := range parts {
				m, _ := part.(map[string]any)
				if m["type"] != "text" {
					return unsupported("tool_result attachment")
				}
			}
			return nil
		}
	}
	if role != "user" {
		return unsupported("non-user " + kind)
	}
	switch kind {
	case "image_url", "input_image":
		if src == ProtocolAnthropicMessages {
			return unsupported(kind)
		}
		if b["file_id"] != nil {
			return unsupported("image file_id")
		}
		im, _ := b["image_url"].(map[string]any)
		if dst == ProtocolAnthropicMessages && (im["detail"] != nil || b["detail"] != nil) {
			return unsupported("image detail")
		}
		if asString(im["url"]) == "" && asString(b["image_url"]) == "" && asString(b["url"]) == "" {
			return unsupported("image source")
		}
	case "image":
		source, _ := b["source"].(map[string]any)
		if src != ProtocolAnthropicMessages || !((source["type"] == "url" && asString(source["url"]) != "") || (source["type"] == "base64" && asString(source["data"]) != "")) {
			return unsupported("image source")
		}
	case "document":
		source, _ := b["source"].(map[string]any)
		if src != ProtocolAnthropicMessages || source["type"] != "base64" || source["media_type"] != "application/pdf" || asString(source["data"]) == "" {
			return unsupported("document source")
		}
		for field := range b {
			if field != "type" && field != "source" && field != "title" {
				return unsupported("document attribute")
			}
		}
	case "input_file", "file":
		if src == ProtocolAnthropicMessages {
			return unsupported(kind)
		}
		file := b
		if kind == "file" {
			file, _ = b["file"].(map[string]any)
		}
		if dst == ProtocolAnthropicMessages && (file["file_id"] != nil || !strings.HasPrefix(asString(file["file_data"]), pdfDataPrefix)) {
			return unsupported("file source")
		}
		if asString(file["file_id"]) == "" && asString(file["file_data"]) == "" {
			return unsupported("file source")
		}
		for k := range file {
			switch k {
			case "filename", "file_id", "file_data":
			case "type":
				if kind != "input_file" {
					return unsupported("file attribute")
				}
			default:
				return unsupported("file attribute")
			}
		}
	default:
		return unsupported("content block " + kind)
	}
	return nil
}
