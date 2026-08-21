package importer

import (
	"bytes"
	"context"
	"html"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	ogTitleMaxBytes = 256 << 10
	ogTitleMaxRunes = 200
)

// FetchOGTitle 抓取页面的 og:title；网络错误、非 200、没找到都返回空串（调用方留空标题）。
func FetchOGTitle(ctx context.Context, client *http.Client, pageURL string) string {
	if client == nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return ""
	}
	if req.Context().Err() != nil {
		return ""
	}
	req.Header.Set("User-Agent", "blog-comment-importer")

	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, ogTitleMaxBytes))
	if err != nil {
		return ""
	}
	title, ok := findOGTitle(body)
	if !ok {
		return ""
	}
	title = strings.TrimSpace(html.UnescapeString(title))
	if !validOGTitle(title) || utf8.RuneCountInString(title) > ogTitleMaxRunes {
		return ""
	}
	return title
}

func findOGTitle(document []byte) (string, bool) {
	for offset := 0; offset < len(document); {
		relativeStart := bytes.IndexByte(document[offset:], '<')
		if relativeStart < 0 {
			return "", false
		}
		start := offset + relativeStart
		if bytes.HasPrefix(document[start:], []byte("<!--")) {
			end := bytes.Index(document[start+4:], []byte("-->"))
			if end < 0 {
				return "", false
			}
			offset = start + 4 + end + 3
			continue
		}
		if !canStartHTMLTag(document[start+1:]) {
			offset = start + 1
			continue
		}

		tag, end, ok := nextHTMLTag(document, start)
		if !ok {
			return "", false
		}
		offset = end
		name, attrs, closing := parseHTMLTag(tag)
		if closing || name == "" {
			continue
		}
		if name == "meta" {
			property, hasProperty := attrs["property"]
			content, hasContent := attrs["content"]
			if hasProperty && hasContent && strings.EqualFold(html.UnescapeString(property), "og:title") {
				return content, true
			}
		}
		if isRawTextElement(name) {
			offset = skipRawTextElement(document, offset, name)
		}
	}
	return "", false
}

func nextHTMLTag(document []byte, start int) ([]byte, int, bool) {
	var quote byte
	for i := start + 1; i < len(document); i++ {
		switch document[i] {
		case '\'', '"':
			switch quote {
			case 0:
				quote = document[i]
			case document[i]:
				quote = 0
			}
		case '>':
			if quote == 0 {
				return document[start+1 : i], i + 1, true
			}
		}
	}
	return nil, len(document), false
}

func parseHTMLTag(tag []byte) (string, map[string]string, bool) {
	i := skipHTMLSpace(tag, 0)
	if i == len(tag) || tag[i] == '!' || tag[i] == '?' {
		return "", nil, false
	}
	closing := tag[i] == '/'
	if closing {
		i = skipHTMLSpace(tag, i+1)
	}
	nameStart := i
	for i < len(tag) && isHTMLNameByte(tag[i]) {
		i++
	}
	if nameStart == i {
		return "", nil, closing
	}
	name := strings.ToLower(string(tag[nameStart:i]))
	if closing {
		return name, nil, true
	}

	attrs := make(map[string]string)
	for i < len(tag) {
		i = skipHTMLSpace(tag, i)
		if i == len(tag) || tag[i] == '/' {
			break
		}
		attrStart := i
		for i < len(tag) && !isHTMLSpace(tag[i]) && tag[i] != '=' && tag[i] != '/' {
			i++
		}
		if attrStart == i {
			i++
			continue
		}
		attrName := strings.ToLower(string(tag[attrStart:i]))
		i = skipHTMLSpace(tag, i)
		value := ""
		if i < len(tag) && tag[i] == '=' {
			i = skipHTMLSpace(tag, i+1)
			if i == len(tag) {
				return name, attrs, false
			}
			if tag[i] == '\'' || tag[i] == '"' {
				quote := tag[i]
				i++
				valueStart := i
				for i < len(tag) && tag[i] != quote {
					i++
				}
				if i == len(tag) {
					return name, attrs, false
				}
				value = string(tag[valueStart:i])
				i++
			} else {
				valueStart := i
				for i < len(tag) && !isHTMLSpace(tag[i]) {
					i++
				}
				value = string(tag[valueStart:i])
			}
		}
		if _, exists := attrs[attrName]; !exists {
			attrs[attrName] = value
		}
	}
	return name, attrs, false
}

func skipRawTextElement(document []byte, offset int, name string) int {
	if name == "plaintext" {
		return len(document)
	}
	for offset < len(document) {
		relativeStart := bytes.IndexByte(document[offset:], '<')
		if relativeStart < 0 {
			return len(document)
		}
		start := offset + relativeStart
		candidate := document[start+1:]
		if len(candidate) > len(name)+1 && candidate[0] == '/' &&
			asciiEqualFold(candidate[1:1+len(name)], name) &&
			(isHTMLSpace(candidate[1+len(name)]) || candidate[1+len(name)] == '>') {
			_, end, ok := nextHTMLTag(document, start)
			if ok {
				return end
			}
			return len(document)
		}
		offset = start + 1
	}
	return len(document)
}

func isRawTextElement(name string) bool {
	switch name {
	case "script", "style", "title", "textarea", "xmp", "iframe", "noembed", "noframes", "plaintext":
		return true
	default:
		return false
	}
}

func validOGTitle(title string) bool {
	if title == "" || !utf8.ValidString(title) {
		return false
	}
	for _, r := range title {
		if r == 0 || (unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r') {
			return false
		}
	}
	return true
}

func asciiEqualFold(value []byte, expected string) bool {
	if len(value) != len(expected) {
		return false
	}
	for i := range value {
		left := value[i]
		if left >= 'A' && left <= 'Z' {
			left += 'a' - 'A'
		}
		if left != expected[i] {
			return false
		}
	}
	return true
}

func skipHTMLSpace(value []byte, offset int) int {
	for offset < len(value) && isHTMLSpace(value[offset]) {
		offset++
	}
	return offset
}

func isHTMLSpace(value byte) bool {
	switch value {
	case ' ', '\t', '\n', '\f', '\r':
		return true
	default:
		return false
	}
}

func isHTMLNameByte(value byte) bool {
	return isASCIIAlpha(value) || value >= '0' && value <= '9' || value == ':' || value == '-' || value == '_'
}

func canStartHTMLTag(value []byte) bool {
	if len(value) == 0 {
		return false
	}
	if isASCIIAlpha(value[0]) || value[0] == '!' || value[0] == '?' {
		return true
	}
	return value[0] == '/' && len(value) > 1 && isASCIIAlpha(value[1])
}

func isASCIIAlpha(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z'
}
