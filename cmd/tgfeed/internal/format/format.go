// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package format renders tgfeed messages and decodes Starlark formatter results.
package format

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strings"

	"go.astrophena.name/base/tgbot"
	"go.astrophena.name/base/tgmarkup"
	"go.astrophena.name/tools/internal/starlark/go2star"

	"github.com/mmcdole/gofeed"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

const maxFormatterSteps = 1_000_000

// Feed carries formatting-relevant feed metadata.
type Feed struct {
	URL    string
	Title  string
	Digest bool
}

// Update contains feed metadata and items to render.
type Update struct {
	Feed  Feed
	Items []*gofeed.Item
}

// Rendered is a formatted outgoing message.
type Rendered struct {
	Text               string
	Keyboard           [][]tgbot.Button
	DisableLinkPreview bool
	Media              []tgbot.Media
}

// ValidationError reports invalid Starlark formatter output.
type ValidationError struct {
	Reason    string
	ValueType string
	TupleLen  int
	Field     string
	FieldType string
}

func (e *ValidationError) Error() string {
	switch e.Reason {
	case "invalid_type":
		return fmt.Sprintf("invalid value type %q", e.ValueType)
	case "invalid_tuple_length":
		return fmt.Sprintf("invalid tuple length %d", e.TupleLen)
	case "invalid_field_type":
		return fmt.Sprintf("invalid %s type %q", e.Field, e.FieldType)
	case "empty_title":
		return "title must not be empty"
	default:
		return "invalid format output"
	}
}

// BuildFormatInput builds formatter input for [CallStarlarkFormatter]
// and a fallback title for [DefaultUpdateMessage].
//
// Update.Items must contain at least one item.
func BuildFormatInput(u Update) (starlark.Value, string) {
	if u.Feed.Digest {
		list := make([]starlark.Value, 0, len(u.Items))
		for _, item := range u.Items {
			list = append(list, ItemToStarlark(item))
		}
		return starlark.NewList(list), fmt.Sprintf("Updates from %s", cmp.Or(u.Feed.Title, u.Feed.URL))
	}

	item := u.Items[0]
	return ItemToStarlark(item), cmp.Or(item.Title, item.Link)
}

// CallStarlarkFormatter evaluates the feed format function with context
// cancellation and an execution step limit.
// Parse the returned value with [ParseFormattedMessage].
func CallStarlarkFormatter(ctx context.Context, formatFn *starlark.Function, items starlark.Value, print func(msg string)) (starlark.Value, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	th := &starlark.Thread{
		Print: func(_ *starlark.Thread, msg string) { print(msg) },
	}
	th.SetMaxExecutionSteps(maxFormatterSteps)
	stop := context.AfterFunc(ctx, func() { th.Cancel(ctx.Err().Error()) })
	defer stop()

	val, err := starlark.Call(th, formatFn, starlark.Tuple{items}, nil)
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	return val, err
}

// ParseFormattedMessage decodes a string or a (text, keyboard?, media?) tuple.
// It returns a [*ValidationError] for an invalid value.
func ParseFormattedMessage(v starlark.Value) (Rendered, error) {
	switch val := v.(type) {
	case starlark.String:
		if val.GoString() == "" {
			return Rendered{}, &ValidationError{
				Reason: "empty_title",
				Field:  "title",
			}
		}
		return Rendered{Text: val.GoString()}, nil
	case starlark.Tuple:
		if len(val) < 1 || len(val) > 3 {
			return Rendered{}, &ValidationError{
				Reason:   "invalid_tuple_length",
				TupleLen: len(val),
			}
		}

		s, ok := val[0].(starlark.String)
		if !ok {
			return Rendered{}, &ValidationError{
				Reason:    "invalid_field_type",
				Field:     "title",
				FieldType: val[0].Type(),
			}
		}
		if s.GoString() == "" {
			return Rendered{}, &ValidationError{
				Reason: "empty_title",
				Field:  "title",
			}
		}

		r := Rendered{Text: s.GoString()}
		if len(val) >= 2 {
			keyboard, err := parseInlineKeyboard(val[1])
			if err != nil {
				return Rendered{}, err
			}
			r.Keyboard = keyboard
		}
		if len(val) >= 3 {
			media, err := parseMediaList(val[2])
			if err != nil {
				return Rendered{}, err
			}
			r.Media = media
		}
		return r, nil
	default:
		return Rendered{}, &ValidationError{
			Reason:    "invalid_type",
			ValueType: v.Type(),
		}
	}
}

func parseMediaList(v starlark.Value) ([]tgbot.Media, error) {
	list, ok := v.(*starlark.List)
	if !ok {
		return nil, &ValidationError{
			Reason:    "invalid_field_type",
			Field:     "media",
			FieldType: v.Type(),
		}
	}

	media := make([]tgbot.Media, 0, list.Len())
	for mediaValue := range list.Elements() {
		mediaDict, ok := mediaValue.(*starlark.Dict)
		if !ok {
			continue
		}
		kind := stringField(mediaDict, "type")
		mediaURL := stringField(mediaDict, "url")
		if kind != "" && mediaURL != "" {
			media = append(media, tgbot.Media{
				Type: kind,
				URL:  mediaURL,
			})
		}
	}
	return media, nil
}

func parseInlineKeyboard(v starlark.Value) ([][]tgbot.Button, error) {
	list, ok := v.(*starlark.List)
	if !ok {
		return nil, &ValidationError{
			Reason:    "invalid_field_type",
			Field:     "keyboard",
			FieldType: v.Type(),
		}
	}

	rows := make([][]tgbot.Button, 0, list.Len())
	for rowValue := range list.Elements() {
		rowList, ok := rowValue.(*starlark.List)
		if !ok {
			continue
		}

		buttons := make([]tgbot.Button, 0, rowList.Len())
		for buttonValue := range rowList.Elements() {
			buttonDict, ok := buttonValue.(*starlark.Dict)
			if !ok {
				continue
			}
			text := stringField(buttonDict, "text")
			link := stringField(buttonDict, "url")
			if text != "" && link != "" {
				buttons = append(buttons, tgbot.Button{
					Text: text,
					URL:  link,
				})
			}
		}
		if len(buttons) > 0 {
			rows = append(rows, buttons)
		}
	}
	return rows, nil
}

func stringField(dict *starlark.Dict, key string) string {
	value, _, err := dict.Get(starlark.String(key))
	if err != nil {
		return ""
	}
	s, _ := starlark.AsString(value)
	return s
}

var markdownLinkReplacer = strings.NewReplacer(
	"(", "%28",
	")", "%29",
	" ", "%20",
	"\t", "%09",
	"\n", "%0A",
	"\r", "%0D",
)

func escapeMarkdownURL(raw string) string { return markdownLinkReplacer.Replace(raw) }

// DefaultUpdateMessage renders a message for feeds without a custom formatter.
func DefaultUpdateMessage(u Update, defaultTitle, messageTemplate string) Rendered {
	if u.Feed.Digest {
		var msg strings.Builder
		fmt.Fprintf(&msg, "**%s**\n\n", tgmarkup.Escape(defaultTitle))
		for _, item := range u.Items {
			title := tgmarkup.Escape(cmp.Or(item.Title, item.Link))
			fmt.Fprintf(&msg, "• [%s](%s)\n", title, escapeMarkdownURL(item.Link))
		}
		return Rendered{
			Text:               msg.String(),
			DisableLinkPreview: true,
		}
	}

	item := u.Items[0]
	msg := fmt.Sprintf(messageTemplate, tgmarkup.Escape(defaultTitle), escapeMarkdownURL(item.Link))
	if parsed, err := url.Parse(item.Link); err == nil {
		switch parsed.Hostname() {
		case "t.me":
			msg += " #tg"
		case "www.youtube.com":
			msg += " #youtube"
		default:
			if tag := sanitizeHashtag(parsed.Hostname()); tag != "" {
				msg += " #" + tag
			}
		}
	}

	var keyboard [][]tgbot.Button
	if strings.HasPrefix(item.GUID, "https://news.ycombinator.com/item?id=") {
		keyboard = [][]tgbot.Button{{
			{Text: "↪ Hacker News", URL: item.GUID},
		}}
	}

	return Rendered{
		Text:     msg,
		Keyboard: keyboard,
	}
}

func sanitizeHashtag(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, s)
}

// ItemToStarlark converts an RSS item into a Starlark struct for feed rules and formatters.
func ItemToStarlark(item *gofeed.Item) starlark.Value {
	categories := make([]starlark.Value, 0, len(item.Categories))
	for _, category := range item.Categories {
		categories = append(categories, starlark.String(category))
	}
	enclosures := make([]starlark.Value, 0, len(item.Enclosures))
	for _, enc := range item.Enclosures {
		enclosures = append(enclosures, starlarkstruct.FromStringDict(
			starlarkstruct.Default,
			starlark.StringDict{
				"url":    starlark.String(enc.URL),
				"type":   starlark.String(enc.Type),
				"length": starlark.String(enc.Length),
			}))
	}
	extensions, err := go2star.To(item.Extensions)
	if err != nil {
		extensions = starlark.NewDict(0)
	}
	return starlarkstruct.FromStringDict(
		starlarkstruct.Default,
		starlark.StringDict{
			"title":       starlark.String(item.Title),
			"url":         starlark.String(item.Link),
			"description": starlark.String(item.Description),
			"content":     starlark.String(item.Content),
			"categories":  starlark.NewList(categories),
			"enclosures":  starlark.NewList(enclosures),
			"extensions":  extensions,
			"guid":        starlark.String(item.GUID),
			"published":   starlark.String(item.Published),
		},
	)
}
