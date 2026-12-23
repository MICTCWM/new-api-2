use serde_core::de::{Deserialize, Deserializer, Error, MapAccess, Visitor};
use std::{fmt, marker::PhantomData};

fn deserialize<'de, T: Output<'de>>(frame: &'de [u8]) -> serde_json::Result<T> {
    let mut json = serde_json::Deserializer::from_slice(frame);
    let output = json.deserialize_map(Object::<T>::Frame)?;
    json.end()?;
    Ok(output)
}

pub(super) fn parse(frame: &[u8]) -> serde_json::Result<(i32, [usize; 4])> {
    let delta: Text = deserialize(frame)?;

    // Visibility considers both aliases. The DTO prefers any non-null
    // reasoning_content, including an empty string, and preserves whitespace.
    let visible = |s: &str| !s.trim().is_empty();
    let reasoning = delta.reasoning_content.is_some_and(visible) || visible(delta.reasoning);
    let bits = i32::from(visible(delta.content)) | (i32::from(reasoning) << 1);
    let span = |s: &str| {
        if s.is_empty() {
            return (0, 0);
        }
        // serde_json can only supply a borrowed &str from the original slice.
        let start = s.as_ptr().addr() - frame.as_ptr().addr();
        (start, start + s.len())
    };
    let (cs, ce) = span(delta.content);
    let (rs, re) = span(delta.reasoning_content.unwrap_or(delta.reasoning));
    Ok((bits, [cs, ce, rs, re]))
}

pub(super) fn edits(frame: &[u8]) -> Option<(i32, [usize; 4])> {
    if frame.first() != Some(&b'{') || frame.last() != Some(&b'}') {
        return None;
    }
    let Edits { id, bits } = deserialize(frame).ok()?;
    let (start, end) = match id {
        Some(id) => {
            let offset = id.as_ptr().addr().checked_sub(frame.as_ptr().addr())?;
            (
                offset.checked_sub(1)?,
                offset.checked_add(id.len())?.checked_add(1)?,
            )
        }
        None => (0, 0),
    };

    // The visitor accepts exactly three objects and no escaped strings. From
    // the root close, the next unquoted closes belong to choice, then delta.
    let mut quoted = false;
    let mut closes = frame
        .iter()
        .enumerate()
        .rev()
        .skip(1)
        .filter_map(|(i, &b)| {
            if b == b'"' {
                quoted = !quoted;
            }
            (b == b'}' && !quoted).then_some(i)
        });
    let choice = closes.next()?;
    let delta = closes.next()?;
    Some((bits, [start, end, delta, choice]))
}

#[derive(Default)]
struct Text<'a> {
    content: &'a str,
    reasoning_content: Option<&'a str>,
    reasoning: &'a str,
}

#[derive(Default)]
struct Edits<'a> {
    id: Option<&'a str>,
    bits: i32,
}

// Specialize the same strict visitor for each ABI without carrying edit
// metadata or checking the chunk marker on the text path.
trait Output<'de>: Default {
    fn text(&mut self) -> Option<&mut Text<'de>> {
        None
    }
    fn edits(&mut self) -> Option<&mut Edits<'de>> {
        None
    }
}

impl<'de> Output<'de> for Text<'de> {
    fn text(&mut self) -> Option<&mut Text<'de>> {
        Some(self)
    }
}

impl<'de> Output<'de> for Edits<'de> {
    fn edits(&mut self) -> Option<&mut Edits<'de>> {
        Some(self)
    }
}

struct Choice<T>(T);
struct Delta<T>(T);

impl<'de, T: Output<'de>> Deserialize<'de> for Choice<T> {
    fn deserialize<D: Deserializer<'de>>(de: D) -> Result<Self, D::Error> {
        de.deserialize_map(Object::Choice).map(Choice)
    }
}

impl<'de, T: Output<'de>> Deserialize<'de> for Delta<T> {
    fn deserialize<D: Deserializer<'de>>(de: D) -> Result<Self, D::Error> {
        de.deserialize_map(Object::Delta(PhantomData)).map(Delta)
    }
}

enum Object<T> {
    Frame,
    Choice,
    Delta(PhantomData<T>),
}

impl<'de, T: Output<'de>> Visitor<'de> for Object<T> {
    type Value = T;

    fn expecting(&self, f: &mut fmt::Formatter) -> fmt::Result {
        f.write_str("a chat stream object")
    }

    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
        // The outer Option tracks presence even for null. Borrowed keys and
        // values reject escapes, so returned spans never need JSON decoding.
        macro_rules! fields {
            ($($field:ident: $ty:ty),+ $(,)?) => {
                $(let mut $field: Option<$ty> = None;)+
                while let Some(key) = map.next_key::<&str>()? {
                    match key {
                        $(stringify!($field) if $field.is_none() => $field = Some(map.next_value()?),)+
                        _ => return Err(A::Error::custom("unknown or duplicate chat field")),
                    }
                }
            };
        }

        match self {
            Self::Frame => {
                fields! {
                    id: &str, object: &str, model: &str, created: i64,
                    system_fingerprint: Option<&str>, service_tier: Option<&str>, usage: (),
                    choices: [Choice<T>; 1],
                }
                let [Choice(mut output)] =
                    choices.ok_or_else(|| A::Error::missing_field("choices"))?;
                if let Some(edits) = output.edits() {
                    if object != Some("chat.completion.chunk") {
                        return Err(A::Error::custom("expected a chat completion chunk"));
                    }
                    edits.id = id;
                    edits.bits |= i32::from(service_tier.is_none())
                        | (i32::from(system_fingerprint.is_none()) << 1);
                }
                Ok(output)
            }
            Self::Choice => {
                fields! {
                    index: isize, finish_reason: Option<&str>, logprobs: (), delta: Delta<T>,
                }
                let Delta(mut output) = delta.ok_or_else(|| A::Error::missing_field("delta"))?;
                if let Some(edits) = output.edits() {
                    edits.bits |= i32::from(logprobs.is_none()) << 2;
                }
                Ok(output)
            }
            Self::Delta(_) => {
                fields! {
                    role: &str, content: Option<&str>, reasoning_content: Option<&str>,
                    reasoning: Option<&str>, refusal: (),
                }
                let mut output = T::default();
                if let Some(edits) = output.edits() {
                    let empty = role.is_none()
                        && content.is_none()
                        && reasoning_content.is_none()
                        && reasoning.is_none()
                        && refusal.is_none();
                    edits.bits = (i32::from(refusal.is_none()) << 3) | (i32::from(empty) << 4);
                }
                if let Some(text) = output.text() {
                    text.content = content.flatten().unwrap_or_default();
                    text.reasoning_content = reasoning_content.flatten();
                    text.reasoning = reasoning.flatten().unwrap_or_default();
                }
                Ok(output)
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use crate::{newapi_chat_delta, newapi_chat_edits};

    const UNTOUCHED: [usize; 4] = [11, 22, 33, 44];

    fn decode(frame: &[u8]) -> (i32, [usize; 4]) {
        let mut spans = UNTOUCHED;
        let bits = unsafe { newapi_chat_delta(frame.as_ptr(), frame.len(), spans.as_mut_ptr()) };
        (bits, spans)
    }

    fn edits(frame: &[u8]) -> (i32, [usize; 4]) {
        let mut spans = UNTOUCHED;
        let bits = unsafe { newapi_chat_edits(frame.as_ptr(), frame.len(), spans.as_mut_ptr()) };
        (bits, spans)
    }

    #[test]
    fn edit_offsets_ignore_braces_in_strings_and_field_order() {
        let frame = r#"{"choices":[{"delta":{"content":"你好 {world} }]" },"finish_reason":"}stop{","index":0} ],
            "object":"chat.completion.chunk","service_tier":"default","id" : "上游}]{id}","model":"m}"}"#;
        let (bits, [start, end, delta, choice]) = edits(frame.as_bytes());
        assert_eq!(bits, 2 | 4 | 8);
        assert_eq!(&frame[start..end], r#""上游}]{id}""#);
        assert_eq!(delta, frame.find(r#"},"finish_reason""#).unwrap());
        assert_eq!(choice, frame.find("} ]").unwrap());
    }

    #[test]
    fn edit_flags_distinguish_absent_null_and_empty() {
        let frame = r#"{"object":"chat.completion.chunk","choices":[{"delta":{
            } }]}"#;
        let delta = frame.find('}').unwrap();
        assert_eq!(edits(frame.as_bytes()), (31, [0, 0, delta, delta + 2]));

        let frame = br#"{"id":"","system_fingerprint":null,"object":"chat.completion.chunk",
            "choices":[{"logprobs":null,"delta":{"refusal":null}}],"service_tier":null,"usage":null}"#;
        let (bits, [start, end, _, _]) = edits(frame);
        assert_eq!((bits, start, end), (0, 6, 8));

        for (fields, expected) in [
            (r#""logprobs":null,"delta":{"content":null}"#, 1 | 8),
            (r#""delta":{"refusal":null}"#, 1 | 4),
            (r#""delta":{"role":"assistant"}"#, 1 | 4 | 8),
        ] {
            let frame = format!(
                r#"{{"system_fingerprint":"fp","object":"chat.completion.chunk","choices":[{{{fields}}}]}}"#
            );
            assert_eq!(edits(frame.as_bytes()).0, expected, "{fields}");
        }
    }

    #[test]
    fn edit_fallback_preserves_output_and_text_path_is_less_restrictive() {
        for frame in [
            r#" {"object":"chat.completion.chunk","choices":[{"delta":{}}]}"#,
            r#"{"object":"chat.completion.chunk","choices":[{"delta":{}}]} "#,
            r#"{"choices":[{"delta":{}}]}"#,
            r#"{"object":"chat.completion","choices":[{"delta":{}}]}"#,
        ] {
            assert_eq!(edits(frame.as_bytes()), (-1, UNTOUCHED), "{frame}");
            assert_eq!(decode(frame.as_bytes()), (0, [0; 4]), "{frame}");
        }
        for frame in [
            "",
            r#"{"object":"chat.completion.chunk","id":null,"choices":[{"delta":{}}]}"#,
            r#"{"object":"chat.completion.chunk","choices":[{"delta":{}}],"id":"a\"}"}"#,
            r#"{"object":"chat.completion.chunk","choices":[{"delta":{}}],"id":"a","id":"b"}"#,
            r#"{"object":"chat.completion.chunk","choices":[{"delta":{}}]}{}"#,
        ] {
            assert_eq!(edits(frame.as_bytes()), (-1, UNTOUCHED), "{frame}");
        }
    }

    #[test]
    fn returns_original_byte_ranges_and_visibility() {
        let frame = r#"  {"usage":null,"id":"聊天","choices":[{"logprobs":null,
            "delta":{"reasoning":"alias","refusal":null,"reasoning_content":" 想 ",
            "content":" [你好] ","role":"assistant"},"finish_reason":null,"index":0}],
            "model":"m","created":1710000000,"object":"chat.completion.chunk",
            "service_tier":"default","system_fingerprint":"fp"}  "#;
        let (bits, [cs, ce, rs, re]) = decode(frame.as_bytes());
        assert_eq!(bits, 3);
        assert_eq!(&frame[cs..ce], " [你好] ");
        assert_eq!(&frame[rs..re], " 想 ");
        assert_eq!(
            decode(br#"{"choices":[{"finish_reason":"stop","delta":{}}]}"#),
            (0, [0; 4])
        );
    }

    #[test]
    fn accepts_null_fingerprint_and_service_tier() {
        let frame = r#"{"choices":[{"delta":{"content":"ok","refusal":null},"logprobs":null}],
            "system_fingerprint":null,"service_tier":null}"#;
        let (bits, [cs, ce, rs, re]) = decode(frame.as_bytes());
        assert_eq!(bits, 1);
        assert_eq!(&frame[cs..ce], "ok");
        assert_eq!((rs, re), (0, 0));
    }

    #[test]
    fn distinguishes_alias_precedence_from_visibility() {
        for (delta, expected, content, reasoning) in [
            (r#"{"content":"　 ","reasoning":" "}"#, 0, "　 ", " "),
            (r#"{"content":"ok","reasoning":null}"#, 1, "ok", ""),
            (r#"{"content":null,"reasoning":" a "}"#, 2, "", " a "),
            (r#"{"reasoning_content":null,"reasoning":"x"}"#, 2, "", "x"),
            (r#"{"reasoning":"x","reasoning_content":""}"#, 2, "", ""),
            (r#"{"reasoning_content":" ","reasoning":"x"}"#, 2, "", " "),
        ] {
            let frame = format!(r#"{{"choices":[{{"delta":{delta}}}]}}"#);
            let (bits, [cs, ce, rs, re]) = decode(frame.as_bytes());
            assert_eq!(bits, expected, "{delta}");
            assert_eq!(
                crate::stream_visibility::classify(frame.as_bytes()).unwrap(),
                bits
            );
            for (start, end, text) in [(cs, ce, content), (rs, re, reasoning)] {
                assert_eq!(&frame[start..end], text, "{delta}");
                if text.is_empty() {
                    assert_eq!((start, end), (0, 0));
                }
            }
        }
    }

    #[test]
    fn checks_native_index_and_int64_created_bounds() {
        for (index, created, expected) in [
            (isize::MIN as i128, i64::MAX as i128, 0),
            (isize::MAX as i128, i64::MIN as i128, 0),
            (isize::MIN as i128 - 1, 0, -1),
            (isize::MAX as i128 + 1, 0, -1),
            (0, i64::MAX as i128 + 1, -1),
            (0, i64::MIN as i128 - 1, -1),
        ] {
            let frame =
                format!(r#"{{"created":{created},"choices":[{{"index":{index},"delta":{{}}}}]}}"#);
            assert_eq!(decode(frame.as_bytes()).0, expected, "{frame}");
        }
    }

    #[test]
    fn falls_back_without_writing_spans() {
        for frame in [
            "",
            "{}",
            r#"[[{"delta":{}}]]"#,
            r#"{"choices":[]}"#,
            r#"{"choices":{"delta":{}}}"#,
            r#"{"choices":[{"delta":{}},{"delta":{}}]}"#,
            r#"{"choices":[[0,null,null,{}]]}"#,
            r#"{"choices":[{}]}"#,
            r#"{"choices":[{"delta":["assistant","text"]}]}"#,
            r#"{"choices":[{"delta":{"content":"ok"}}]}{}"#,
            r#"{"choices":[{"delta":{}}],"usage":{"total_tokens":1}}"#,
            r#"{"choices":[{"delta":{}}],"extra":null}"#,
            r#"{"choices":[{"delta":{},"text":"completion"}]}"#,
            r#"{"choices":[{"delta":{"content":"x","reasoning":"y","tool_calls":[]}}]}"#,
            r#"{"choices":[{"delta":{}}],"usage":null,"usage":null}"#,
            r#"{"choices":[{"delta":{}}],"system_fingerprint":null,"system_fingerprint":null}"#,
            r#"{"choices":[{"delta":{}}],"service_tier":null,"service_tier":null}"#,
            r#"{"choices":[{"delta":{},"delta":{}}]}"#,
            r#"{"choices":[{"delta":{"content":null,"content":"x"}}]}"#,
            r#"{"Choices":[{"delta":{}}]}"#,
            r#"{"choices":[{"Delta":{}}]}"#,
            r#"{"choices":[{"delta":{"Content":"x"}}]}"#,
            r#"{"choices":[{"delta":{}}],"model":null}"#,
            r#"{"choices":[{"delta":{}}],"created":1e2}"#,
            r#"{"choices":[{"delta":{},"index":0.0}]}"#,
            r#"{"choices":[{"delta":{},"logprobs":{}}]}"#,
            r#"{"choices":[{"delta":{},"finish_reason":false}]}"#,
            r#"{"choices":[{"delta":{"refusal":"no"}}]}"#,
            r#"{"choices":[{"delta":{"role":null}}]}"#,
            r#"{"choices":[{"delta":{"content":[]}}]}"#,
            r#"{"choices":[{"delta":{"con\u0074ent":"a"}}]}"#,
            r#"{"choices":[{"delta":{"content":"a\nb"}}]}"#,
            r#"{"choices":[{"delta":{"reasoning":"\uD83D\uDE00"}}]}"#,
            r#"{"choices":[{"delta":{"reasoning_content":"\ud800"}}]}"#,
        ] {
            assert_eq!(decode(frame.as_bytes()), (-1, UNTOUCHED), "{frame}");
            let chunk = frame.replacen('{', r#"{"object":"chat.completion.chunk","#, 1);
            assert_eq!(edits(chunk.as_bytes()), (-1, UNTOUCHED), "{chunk}");
        }
        let invalid = b"{\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"\xff\"}}]}";
        assert_eq!(decode(invalid), (-1, UNTOUCHED));
        assert_eq!(edits(invalid), (-1, UNTOUCHED));
    }
}
