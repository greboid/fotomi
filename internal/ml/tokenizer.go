package ml

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// tokenizer is a CLIP byte-level BPE tokenizer read from a Hugging Face tokenizer.json.
type tokenizer struct {
	vocab      map[string]int32
	ranks      map[[2]string]int
	byteRunes  [256]rune
	start, end int32
	pad        int32
	length     int
	split      *regexp.Regexp
}

var clipSplit = regexp.MustCompile(`<\|startoftext\|>|<\|endoftext\|>|'s|'t|'re|'ve|'m|'ll|'d|[\p{L}]+|[\p{N}]|[^\s\p{L}\p{N}]+`)
var whitespace = regexp.MustCompile(`\s+`)

func loadTokenizer(path string, length int) (*tokenizer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file struct {
		Model struct {
			Vocab  map[string]int32 `json:"vocab"`
			Merges json.RawMessage  `json:"merges"`
		} `json:"model"`
		AddedTokens []struct {
			ID      int32  `json:"id"`
			Content string `json:"content"`
		} `json:"added_tokens"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	t := &tokenizer{vocab: file.Model.Vocab, ranks: map[[2]string]int{}, length: length, split: clipSplit}

	// Merges are either "a b" strings or ["a", "b"] pairs depending on the tokenizers version.
	var pairs [][2]string
	if err := json.Unmarshal(file.Model.Merges, &pairs); err != nil {
		var lines []string
		if err := json.Unmarshal(file.Model.Merges, &lines); err != nil {
			return nil, fmt.Errorf("parsing merges in %s: %w", path, err)
		}
		for _, l := range lines {
			a, b, _ := strings.Cut(l, " ")
			pairs = append(pairs, [2]string{a, b})
		}
	}
	for i, p := range pairs {
		t.ranks[p] = i
	}

	ids := map[string]int32{}
	maps.Copy(ids, t.vocab)
	for _, a := range file.AddedTokens {
		ids[a.Content] = a.ID
	}
	var ok bool
	if t.start, ok = ids["<|startoftext|>"]; !ok {
		return nil, fmt.Errorf("%s has no start token", path)
	}
	if t.end, ok = ids["<|endoftext|>"]; !ok {
		return nil, fmt.Errorf("%s has no end token", path)
	}
	t.pad = t.end
	t.byteRunes = bytesToUnicode()
	return t, nil
}

// bytesToUnicode is GPT-2's reversible mapping from bytes to printable runes.
func bytesToUnicode() [256]rune {
	var m [256]rune
	n := 0
	for b := range 256 {
		if (b >= '!' && b <= '~') || (b >= 0xA1 && b <= 0xAC) || (b >= 0xAE && b <= 0xFF) {
			m[b] = rune(b)
		} else {
			m[b] = rune(256 + n)
			n++
		}
	}
	return m
}

// Encode always returns t.length IDs: start, tokens, end, padding.
func (t *tokenizer) Encode(text string) []int32 {
	text = norm.NFC.String(text)
	text = strings.ToLower(whitespace.ReplaceAllString(text, " "))

	ids := []int32{t.start}
	for _, word := range t.split.FindAllString(text, -1) {
		switch word {
		case "<|startoftext|>":
			ids = append(ids, t.start)
			continue
		case "<|endoftext|>":
			ids = append(ids, t.end)
			continue
		}
		var sb strings.Builder
		for _, b := range []byte(word) {
			sb.WriteRune(t.byteRunes[b])
		}
		for _, tok := range t.bpe(sb.String()) {
			if id, ok := t.vocab[tok]; ok {
				ids = append(ids, id)
			} else {
				ids = append(ids, t.end)
			}
		}
	}
	if len(ids) > t.length-1 {
		ids = ids[:t.length-1]
	}
	ids = append(ids, t.end)
	for len(ids) < t.length {
		ids = append(ids, t.pad)
	}
	return ids
}

func (t *tokenizer) bpe(word string) []string {
	var parts []string
	for _, r := range word {
		parts = append(parts, string(r))
	}
	if len(parts) == 0 {
		return nil
	}
	parts[len(parts)-1] += "</w>"
	for len(parts) > 1 {
		best, bestRank := -1, 0
		for i := range len(parts) - 1 {
			if r, ok := t.ranks[[2]string{parts[i], parts[i+1]}]; ok && (best < 0 || r < bestRank) {
				best, bestRank = i, r
			}
		}
		if best < 0 {
			break
		}
		a, b := parts[best], parts[best+1]
		merged := parts[:0:0]
		for i := 0; i < len(parts); i++ {
			if i < len(parts)-1 && parts[i] == a && parts[i+1] == b {
				merged = append(merged, a+b)
				i++
			} else {
				merged = append(merged, parts[i])
			}
		}
		parts = merged
	}
	return parts
}
