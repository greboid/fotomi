package media

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	nsRDF       = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	nsExif      = "http://ns.adobe.com/exif/1.0/"
	nsTIFF      = "http://ns.adobe.com/tiff/1.0/"
	nsXMP       = "http://ns.adobe.com/xap/1.0/"
	nsPhotoshop = "http://ns.adobe.com/photoshop/1.0/"
)

// ReadSidecar extracts the capture time, location, make and model from an XMP sidecar.
func ReadSidecar(path string) (Metadata, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Metadata{}, err
	}
	props, err := xmpProperties(data)
	if err != nil {
		return Metadata{}, err
	}
	var md Metadata
	for _, key := range []string{nsExif + "DateTimeOriginal", nsXMP + "CreateDate", nsPhotoshop + "DateCreated"} {
		if t, ok := parseXMPDate(props[key]); ok {
			md.CapturedAt = &t
			break
		}
	}
	lat, latOK := parseXMPCoordinate(props[nsExif+"GPSLatitude"], 90)
	lon, lonOK := parseXMPCoordinate(props[nsExif+"GPSLongitude"], 180)
	if latOK && lonOK {
		md.Latitude, md.Longitude = &lat, &lon
	}
	md.Make = strings.TrimSpace(props[nsTIFF+"Make"])
	md.Model = strings.TrimSpace(props[nsTIFF+"Model"])
	return md, nil
}

// Override replaces fields with those set in o.
func (m *Metadata) Override(o Metadata) {
	if o.CapturedAt != nil {
		m.CapturedAt = o.CapturedAt
	}
	if o.Latitude != nil && o.Longitude != nil {
		m.Latitude, m.Longitude = o.Latitude, o.Longitude
	}
	if o.Make != "" {
		m.Make = o.Make
	}
	if o.Model != "" {
		m.Model = o.Model
	}
}

// xmpProperties maps namespace URI + local name to the first value of each property, whether written as an
// attribute or as element text (including the first rdf:li of a container).
func xmpProperties(data []byte) (map[string]string, error) {
	props := map[string]string{}
	d := xml.NewDecoder(bytes.NewReader(data))
	var stack []xml.Name
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return props, nil
		}
		if err != nil {
			return nil, fmt.Errorf("parsing XMP: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name)
			for _, a := range t.Attr {
				if a.Name.Space != "" && a.Name.Space != "xmlns" && a.Name.Space != nsRDF {
					setFirst(props, a.Name.Space+a.Name.Local, a.Value)
				}
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			text := strings.TrimSpace(string(t))
			if text == "" {
				continue
			}
			for _, s := range slices.Backward(stack) {
				if s.Space != nsRDF {
					setFirst(props, s.Space+s.Local, text)
					break
				}
			}
		}
	}
}

func setFirst(m map[string]string, key, value string) {
	if _, ok := m[key]; !ok {
		m[key] = value
	}
}

// parseXMPDate treats dates without an offset as local time, as for embedded metadata.
func parseXMPDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// parseXMPCoordinate accepts "DDD,MM.mmk", "DDD,MM,SSk" or a signed decimal, where k is N, S, E or W.
func parseXMPCoordinate(s string, limit float64) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	sign := 1.0
	switch s[len(s)-1] {
	case 'S', 's', 'W', 'w':
		sign = -1
		s = s[:len(s)-1]
	case 'N', 'n', 'E', 'e':
		s = s[:len(s)-1]
	}
	parts := strings.Split(s, ",")
	if len(parts) > 3 {
		return 0, false
	}
	value := 0.0
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return 0, false
		}
		value += f / math.Pow(60, float64(i))
	}
	value *= sign
	if math.IsNaN(value) || math.Abs(value) > limit {
		return 0, false
	}
	return value, true
}

func formatXMPCoordinate(v float64, pos, neg byte) string {
	ref := pos
	if v < 0 {
		ref, v = neg, -v
	}
	deg := math.Floor(v)
	return fmt.Sprintf("%d,%.6f%c", int(deg), (v-deg)*60, ref)
}

// WriteSidecarLocation sets the GPS position in an XMP sidecar, creating it if it does not exist. Other content
// in an existing sidecar is left as it was.
func WriteSidecarLocation(path string, lat, lon float64) error {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	latText, lonText := formatXMPCoordinate(lat, 'N', 'S'), formatXMPCoordinate(lon, 'E', 'W')
	var out []byte
	if len(bytes.TrimSpace(data)) == 0 {
		out = newSidecar(latText, lonText)
	} else if out, err = setSidecarLocation(data, latText, lonText); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func newSidecar(lat, lon string) []byte {
	return fmt.Appendf(nil, `<?xpacket begin="%s" id="W5M0MpCehiHzreSzNTczkc9d"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/">
 <rdf:RDF xmlns:rdf="%s">
  <rdf:Description rdf:about="" xmlns:exif="%s" exif:GPSLatitude="%s" exif:GPSLongitude="%s"/>
 </rdf:RDF>
</x:xmpmeta>
<?xpacket end="w"?>
`, "\ufeff", nsRDF, nsExif, lat, lon)
}

type textEdit struct {
	start, end int64
	text       string
}

// setSidecarLocation removes any existing GPS position and adds the new one to the first rdf:Description.
// It edits the original bytes rather than re-encoding, to preserve everything else.
func setSidecarLocation(data []byte, lat, lon string) ([]byte, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	scopes := []map[string]string{{"xml": "http://www.w3.org/XML/1998/namespace"}}
	resolve := func(prefix string) string {
		for _, scope := range slices.Backward(scopes) {
			if uri, ok := scope[prefix]; ok {
				return uri
			}
		}
		return ""
	}
	isGPS := func(n xml.Name) bool {
		return n.Space != "" && resolve(n.Space) == nsExif && (n.Local == "GPSLatitude" || n.Local == "GPSLongitude")
	}

	var edits []textEdit
	var desc *textEdit
	removeFrom, removeDepth := int64(-1), 0
	for {
		start := d.InputOffset()
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parsing XMP: %w", err)
		}
		end := d.InputOffset()
		switch t := tok.(type) {
		case xml.StartElement:
			scope := map[string]string{}
			for _, a := range t.Attr {
				switch {
				case a.Name.Space == "xmlns":
					scope[a.Name.Local] = a.Value
				case a.Name.Space == "" && a.Name.Local == "xmlns":
					scope[""] = a.Value
				}
			}
			scopes = append(scopes, scope)
			selfClosing := bytes.HasSuffix(data[start:end], []byte("/>"))
			switch {
			case desc == nil && resolve(t.Name.Space) == nsRDF && t.Name.Local == "Description":
				desc = &textEdit{start: start, end: end, text: rewriteStartTag(t, selfClosing, resolve, isGPS, lat, lon)}
			case slices.ContainsFunc(t.Attr, func(a xml.Attr) bool { return isGPS(a.Name) }):
				edits = append(edits, textEdit{start: start, end: end, text: rewriteStartTag(t, selfClosing, resolve, isGPS, "", "")})
			}
			if removeFrom < 0 && isGPS(t.Name) {
				removeFrom, removeDepth = start, len(scopes)
			}
		case xml.EndElement:
			if removeFrom >= 0 && len(scopes) == removeDepth {
				edits = append(edits, textEdit{start: removeFrom, end: end})
				removeFrom = -1
			}
			scopes = scopes[:len(scopes)-1]
		}
	}
	if desc == nil {
		return nil, errors.New("XMP has no rdf:Description to add a location to")
	}
	edits = append(edits, *desc)
	slices.SortFunc(edits, func(a, b textEdit) int { return int(b.start - a.start) })
	out := slices.Clone(data)
	for _, e := range edits {
		out = slices.Concat(out[:e.start], []byte(e.text), out[e.end:])
	}
	return out, nil
}

// rewriteStartTag drops GPS attributes, then adds lat and lon unless they are empty.
func rewriteStartTag(t xml.StartElement, selfClosing bool, resolve func(string) string, isGPS func(xml.Name) bool, lat, lon string) string {
	qname := func(n xml.Name) string {
		if n.Space == "" {
			return n.Local
		}
		return n.Space + ":" + n.Local
	}
	var b strings.Builder
	b.WriteString("<" + qname(t.Name))
	var prefix string
	for _, a := range t.Attr {
		if isGPS(a.Name) {
			continue
		}
		b.WriteString(" " + qname(a.Name) + `="`)
		_ = xml.EscapeText(&b, []byte(a.Value))
		b.WriteString(`"`)
	}
	if lat != "" {
		for _, candidate := range []string{"exif", "fotomiexif"} {
			if uri := resolve(candidate); uri == nsExif || uri == "" {
				prefix = candidate
				if uri == "" {
					fmt.Fprintf(&b, ` xmlns:%s="%s"`, prefix, nsExif)
				}
				break
			}
		}
		fmt.Fprintf(&b, ` %s:GPSLatitude="%s" %s:GPSLongitude="%s"`, prefix, lat, prefix, lon)
	}
	if selfClosing {
		b.WriteString("/>")
	} else {
		b.WriteString(">")
	}
	return b.String()
}
