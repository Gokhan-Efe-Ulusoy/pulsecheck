package telegram

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// maxChatIDRunes bounds a chat identifier before it reaches the URL or body.
const maxChatIDRunes = 128

// NormalizeChatID accepts a Telegram chat identifier as a string or an integer
// and returns its canonical string form. Numeric values are rendered in
// decimal; channel usernames keep their leading @. The result is safe to place
// in a URL path and in a JSON body.
func NormalizeChatID(value any) (string, error) {
	switch v := value.(type) {
	case string:
		return normalizeChatIDString(v)
	case int:
		return formatSigned(int64(v))
	case int8:
		return formatSigned(int64(v))
	case int16:
		return formatSigned(int64(v))
	case int32:
		return formatSigned(int64(v))
	case int64:
		return formatSigned(v)
	case uint:
		return formatUnsigned(uint64(v))
	case uint8:
		return formatUnsigned(uint64(v))
	case uint16:
		return formatUnsigned(uint64(v))
	case uint32:
		return formatUnsigned(uint64(v))
	case uint64:
		return formatUnsigned(v)
	default:
		return "", errors.New("telegram: chat_id must be a string or an integer")
	}
}

// parseChatIDNumber converts a canonical numeric chat ID to an int64 so the
// request sends it as a JSON number rather than a quoted string.
func parseChatIDNumber(value string) (int64, error) {
	return strconv.ParseInt(value, 10, 64)
}

func formatSigned(value int64) (string, error) {
	if value == 0 {
		return "", errors.New("telegram: chat_id must not be zero")
	}
	return strconv.FormatInt(value, 10), nil
}

func formatUnsigned(value uint64) (string, error) {
	if value == 0 {
		return "", errors.New("telegram: chat_id must not be zero")
	}
	if value > math.MaxInt64 {
		return "", errors.New("telegram: chat_id is out of range")
	}
	return strconv.FormatUint(value, 10), nil
}

func normalizeChatIDString(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errors.New("telegram: chat_id is required")
	}
	if len(value) > maxChatIDRunes {
		return "", errors.New("telegram: chat_id is too long")
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("telegram: chat_id contains an invalid character")
		}
	}

	if strings.HasPrefix(value, "@") {
		name := value[1:]
		if name == "" || len(name) > 64 {
			return "", errors.New("telegram: chat_id username is invalid")
		}
		for _, r := range name {
			switch {
			case r >= 'a' && r <= 'z',
				r >= 'A' && r <= 'Z',
				r >= '0' && r <= '9',
				r == '_':
			default:
				return "", errors.New("telegram: chat_id username contains an invalid character")
			}
		}
		return value, nil
	}

	digits := value
	if strings.HasPrefix(digits, "-") {
		digits = digits[1:]
	}
	if digits == "" {
		return "", errors.New("telegram: chat_id must be numeric or a @username")
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return "", errors.New("telegram: chat_id must be numeric or a @username")
		}
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return "", errors.New("telegram: chat_id is out of range")
	}
	if number == 0 {
		return "", errors.New("telegram: chat_id must not be zero")
	}
	return strconv.FormatInt(number, 10), nil
}
