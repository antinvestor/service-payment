// Copyright 2023-2026 Ant Investor Ltd
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package documents_test

import (
	"bytes"
	"compress/zlib"
	"io"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var (
	pdfStream  = regexp.MustCompile(`(?s)stream\r?\n(.*?)endstream`)
	pdfBfRange = regexp.MustCompile(`<([0-9A-Fa-f]{4})><([0-9A-Fa-f]{4})><([0-9A-Fa-f]{4})>`)
	pdfTJ      = regexp.MustCompile(`\[<([0-9A-Fa-f]*)>\] TJ`)
)

// pdfText extracts the text a PDF draws: each text run on its own line,
// decoded through the fonts' ToUnicode maps. It reads only what RenderPDF
// writes (Identity-H fonts, one hex string per TJ), which is enough to
// check what a reader of the PDF sees.
func pdfText(t *testing.T, raw []byte) string {
	t.Helper()
	var streams [][]byte
	for _, m := range pdfStream.FindAllSubmatch(raw, -1) {
		body := m[1]
		if zr, err := zlib.NewReader(bytes.NewReader(body)); err == nil {
			if inflated, rErr := io.ReadAll(zr); rErr == nil {
				body = inflated
			}
		}
		streams = append(streams, body)
	}
	glyphs := map[uint64]rune{}
	for _, s := range streams {
		if !bytes.Contains(s, []byte("beginbfrange")) {
			continue
		}
		for _, m := range pdfBfRange.FindAllSubmatch(s, -1) {
			lo, _ := strconv.ParseUint(string(m[1]), 16, 32)
			hi, _ := strconv.ParseUint(string(m[2]), 16, 32)
			u, _ := strconv.ParseUint(string(m[3]), 16, 32)
			for g := lo; g <= hi; g++ {
				glyphs[g] = rune(u + g - lo)
			}
		}
	}
	require.NotEmpty(t, glyphs, "the PDF maps its glyphs to text")
	var out strings.Builder
	for _, s := range streams {
		for _, m := range pdfTJ.FindAllSubmatch(s, -1) {
			hex := string(m[1])
			for i := 0; i+4 <= len(hex); i += 4 {
				g, _ := strconv.ParseUint(hex[i:i+4], 16, 32)
				out.WriteRune(glyphs[g])
			}
			out.WriteByte('\n')
		}
	}
	return out.String()
}
