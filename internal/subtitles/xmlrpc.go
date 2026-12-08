package subtitles

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// A small XML-RPC client: what OpenSubtitles.org's API speaks.

// xrpcCall calls method with params (string, int, []any, map[string]any) and
// returns the answer as string, int, float64, bool, []byte (base64), []any or
// map[string]any.
func xrpcCall(ctx context.Context, url, method string, params ...any) (any, error) {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0"?><methodCall><methodName>` + method + `</methodName><params>`)
	for _, p := range params {
		b.WriteString("<param>")
		xrpcEncode(&b, p)
		b.WriteString("</param>")
	}
	b.WriteString("</params></methodCall>")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &b)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "text/xml")
	req.Header.Set("User-Agent", userAgent)
	body, status, err := do(req)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, httpErr("OpenSubtitles.org", status)
	}
	return xrpcDecode(body)
}

func xrpcEncode(b *bytes.Buffer, v any) {
	b.WriteString("<value>")
	switch x := v.(type) {
	case string:
		b.WriteString("<string>" + html.EscapeString(x) + "</string>")
	case int:
		b.WriteString("<int>" + strconv.Itoa(x) + "</int>")
	case []any:
		b.WriteString("<array><data>")
		for _, e := range x {
			xrpcEncode(b, e)
		}
		b.WriteString("</data></array>")
	case map[string]any:
		b.WriteString("<struct>")
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString("<member><name>" + html.EscapeString(k) + "</name>")
			xrpcEncode(b, x[k])
			b.WriteString("</member>")
		}
		b.WriteString("</struct>")
	default:
		panic(fmt.Sprintf("xmlrpc: cannot send %T", v))
	}
	b.WriteString("</value>")
}

// xrpcDecode reads a methodResponse.
func xrpcDecode(body []byte) (any, error) {
	d := xml.NewDecoder(bytes.NewReader(body))
	for {
		t, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("xmlrpc: %w", err)
		}
		if se, ok := t.(xml.StartElement); ok {
			switch se.Name.Local {
			case "fault":
				v, _ := readValue(d)
				return nil, fmt.Errorf("xmlrpc fault: %v", v)
			case "value":
				return readValueBody(d)
			}
		}
	}
}

// readValue reads the next <value> element.
func readValue(d *xml.Decoder) (any, error) {
	for {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := t.(xml.StartElement); ok && se.Name.Local == "value" {
			return readValueBody(d)
		}
	}
}

// readValueBody reads what is inside <value> and its end tag.
func readValueBody(d *xml.Decoder) (any, error) {
	var text strings.Builder
	var out any
	typed := false
	for {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		switch x := t.(type) {
		case xml.CharData:
			text.Write(x)
		case xml.EndElement: // </value>
			if !typed {
				return text.String(), nil // no type: a string
			}
			return out, nil
		case xml.StartElement:
			typed = true
			switch x.Name.Local {
			case "struct":
				m := map[string]any{}
				for {
					name, v, more, err := readMember(d)
					if err != nil {
						return nil, err
					}
					if !more {
						break
					}
					m[name] = v
				}
				out = m
			case "array":
				var list []any
				for {
					t, err := d.Token()
					if err != nil {
						return nil, err
					}
					if se, ok := t.(xml.StartElement); ok && se.Name.Local == "value" {
						v, err := readValueBody(d)
						if err != nil {
							return nil, err
						}
						list = append(list, v)
					}
					if ee, ok := t.(xml.EndElement); ok && ee.Name.Local == "array" {
						break
					}
				}
				out = list
			default:
				var s string
				if err := d.DecodeElement(&s, &x); err != nil {
					return nil, err
				}
				switch x.Name.Local {
				case "int", "i4", "i8":
					out, _ = strconv.Atoi(strings.TrimSpace(s))
				case "double":
					out, _ = strconv.ParseFloat(strings.TrimSpace(s), 64)
				case "boolean":
					out = strings.TrimSpace(s) == "1"
				case "base64":
					out, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
					if err != nil {
						return nil, err
					}
				default:
					out = s
				}
			}
		}
	}
}

// readMember reads one <member> of a struct; more is false at </struct>.
func readMember(d *xml.Decoder) (name string, v any, more bool, err error) {
	for {
		t, err := d.Token()
		if err != nil {
			return "", nil, false, err
		}
		switch x := t.(type) {
		case xml.EndElement:
			if x.Name.Local == "struct" {
				return "", nil, false, nil
			}
		case xml.StartElement:
			switch x.Name.Local {
			case "name":
				if err := d.DecodeElement(&name, &x); err != nil {
					return "", nil, false, err
				}
			case "value":
				v, err = readValueBody(d)
				return name, v, true, err
			}
		}
	}
}

var errXRPCShape = errors.New("unexpected answer")

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func readAll(r io.Reader) ([]byte, error) { return io.ReadAll(io.LimitReader(r, maxFile)) }
