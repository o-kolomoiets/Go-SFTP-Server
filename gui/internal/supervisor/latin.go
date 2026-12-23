// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"strings"
	"unicode"
)

// latin are the letters from a to z that stand for others in the names
// gosftpd takes, which have no others: for those of the Latin alphabet with
// a mark, and for the Cyrillic ones.
var latin = map[string]string{
	"a": "àáâãäåāăąа", "ae": "æ", "b": "б", "c": "çćĉċčћ", "ch": "ч",
	"d": "ďđðдђ", "dz": "ѕџ", "e": "èéêëēĕėęěеёэє", "f": "ф", "g": "ĝğġģгґѓ",
	"h": "ĥħ", "i": "ìíîïĩīĭįıİиійї", "j": "ĵј", "k": "ķкќ", "kh": "х",
	"l": "ĺļľŀłл", "lj": "љ", "m": "м", "n": "ñńņňн", "nj": "њ",
	"o": "òóôõöøōŏőо", "oe": "œ", "p": "п", "r": "ŕŗřр", "s": "śŝşšșс",
	"sh": "ш", "shch": "щ", "ss": "ß", "t": "ţťŧțт", "th": "þ", "ts": "ц",
	"u": "ùúûüũūŭůűųуў", "v": "в", "w": "ŵ", "y": "ýÿŷы", "yu": "ю",
	"ya": "я", "z": "źżžз", "zh": "ж", "": "ьъ",
}

// Latin writes the letters of s that are not from a to z with ones that
// are, as far as it knows them: "Übergabe" as "Ubergabe", "Фото" as
// "Foto".
func Latin(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			continue // the mark of a letter, which macOS writes on its own
		}
		b.WriteString(latinOf(r))
	}
	return b.String()
}

func latinOf(r rune) string {
	small := unicode.ToLower(r)
	for out, letters := range latin {
		switch {
		case !strings.ContainsRune(letters, small) && !strings.ContainsRune(letters, r):
		case small == r || out == "":
			return out
		default:
			return strings.ToUpper(out[:1]) + out[1:]
		}
	}
	return string(r)
}
