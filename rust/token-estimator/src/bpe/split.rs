// Low bits of newBPEClasses; Lm and Lo have both letter bits. The high byte
// carries the ASCII result of regexp2's unicode.ToLower for (?i:...).
const UPPER: u16 = 1;
const LOWER: u16 = 2;
const LETTER: u16 = UPPER | LOWER;
const MARK: u16 = 4;
const NUMBER: u16 = 8;
const SPACE: u16 = 16;

pub(super) struct Splitter<'a> {
    pub classes: &'a [u16],
    pub o200k: bool,
}

impl Splitter<'_> {
    fn class(&self, ch: char) -> u16 {
        self.classes.get(ch as usize).copied().unwrap_or_default()
    }

    fn contraction(&self, text: &str) -> usize {
        let Some(tail) = text.strip_prefix('\'') else {
            return 0;
        };
        let mut chars = tail.chars();
        let Some(first) = chars.next() else {
            return 0;
        };
        let second = match (self.class(first) >> 8) as u8 {
            b's' | b't' | b'm' | b'd' => return 1 + first.len_utf8(),
            b'r' | b'v' => b'e',
            b'l' => b'l',
            _ => return 0,
        };
        match chars.next() {
            Some(ch) if (self.class(ch) >> 8) as u8 == second => {
                1 + first.len_utf8() + ch.len_utf8()
            }
            _ => 0,
        }
    }

    // Match the alternatives in tokenizer v0.6.2's order, anchored at the
    // current position. Every successful length ends at a rune boundary.
    pub fn next_len(&self, text: &str) -> Option<usize> {
        if !self.o200k {
            let n = self.contraction(text);
            if n != 0 {
                return Some(n);
            }
        }

        let mut end = 0;
        let mut last_lower = 0;
        let mut lower_only = false;
        for (i, ch) in text.char_indices() {
            let class = self.class(ch);
            let word = if self.o200k && class & MARK != 0 {
                LETTER
            } else {
                class & LETTER
            };
            if word == 0 {
                if i == 0 && class & NUMBER == 0 && !matches!(ch, '\r' | '\n') {
                    continue; // optional non-letter prefix
                }
                break;
            }
            if self.o200k {
                // U*D+ precedes U+D*. U and D overlap on Lm, Lo and M. Before
                // a pure Ll, U* can backtrack to the last shared character;
                // after it, only D can continue. An initial M also belongs to
                // both, even when the optional prefix has to backtrack.
                if lower_only && word == UPPER {
                    break;
                }
                lower_only |= word == LOWER;
                if word & LOWER != 0 {
                    last_lower = i + ch.len_utf8();
                }
            }
            end = i + ch.len_utf8();
        }
        if end != 0 {
            if self.o200k {
                if last_lower != 0 {
                    end = last_lower;
                }
                end += self.contraction(text.get(end..)?);
            }
            return Some(end);
        }

        for ch in text.chars().take(3) {
            if self.class(ch) & NUMBER == 0 {
                break;
            }
            end += ch.len_utf8();
        }
        if end != 0 {
            return Some(end);
        }

        // Only an ASCII space can prefix punctuation. o200k also eats
        // slashes after the line break(s).
        for (i, ch) in text.char_indices() {
            if i == 0 && ch == ' ' {
                continue;
            }
            if self.class(ch) & (SPACE | LETTER | NUMBER) != 0 {
                break;
            }
            end = i + ch.len_utf8();
        }
        if end != 0 {
            for &byte in text.as_bytes().get(end..)? {
                if !matches!(byte, b'\r' | b'\n') && !(self.o200k && byte == b'/') {
                    break;
                }
                end += 1;
            }
            return Some(end);
        }

        // \s*[\r\n]+ | \s+(?!\S) | \s+
        let mut through_newline = 0;
        let mut previous = 0;
        for (i, ch) in text.char_indices() {
            if self.class(ch) & SPACE == 0 {
                break;
            }
            previous = i;
            end = i + ch.len_utf8();
            if matches!(ch, '\r' | '\n') {
                through_newline = end;
            }
        }
        if through_newline != 0 {
            return Some(through_newline);
        }
        if end < text.len() && previous != 0 {
            return Some(previous);
        }
        (end != 0).then_some(end)
    }
}
