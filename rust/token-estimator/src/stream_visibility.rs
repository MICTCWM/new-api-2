use serde_core::de::{DeserializeSeed, Deserializer, Error, MapAccess, SeqAccess, Visitor};
use std::{borrow::Cow, fmt};

const CONTENT: i32 = 1;
const REASONING: i32 = 2;

// Each live object keeps its keys on the native stack. For small thread stacks,
// cap object width and stop nesting well before serde_json's recursion limit.
const MAX_DEPTH: u8 = 24;
const MAX_KEYS: usize = 24;

pub(super) fn classify(frame: &[u8]) -> serde_json::Result<i32> {
    let mut json = serde_json::Deserializer::from_slice(frame);
    let value = Field::default().deserialize(&mut json)?;
    json.end()?;
    Ok(value.bits)
}

fn lowercase(s: &str) -> Cow<'_, str> {
    if s.bytes().any(|b| b.is_ascii_uppercase()) {
        Cow::Owned(s.to_ascii_lowercase())
    } else {
        Cow::Borrowed(s)
    }
}

fn visible_event(event: &str) -> bool {
    matches!(
        event,
        "tool_use"
            | "server_tool_use"
            | "function_call"
            | "custom_tool_call"
            | "image_generation_call"
            | "web_search_call"
            | "web_search_tool_result"
            | "file_search_call"
            | "computer_call"
            | "code_interpreter_call"
            | "code_execution_tool_result"
            | "mcp_call"
            | "mcp_call_output"
            | "mcp_tool_use"
            | "mcp_tool_result"
            | "mcp_list_tools"
            | "mcp_approval_request"
    ) || event.contains("image_generation.completed")
        || event.contains("image_edit.completed")
        || event.contains("image_generation.partial_image")
        || event.contains("image_edit.partial_image")
}

// Only bits propagate beyond the immediate parent.
#[derive(Default)]
struct Summary {
    bits: i32,
    nonempty: bool,
    text: bool,
    reasoning_type: bool,
}

#[derive(Default)]
struct Field {
    depth: u8,
    is_type: bool,
}

impl Field {
    fn enter_container<E: Error>(self) -> Result<u8, E> {
        if self.depth >= MAX_DEPTH {
            return Err(E::custom("stream nesting limit exceeded"));
        }
        Ok(self.depth + 1)
    }
}

impl<'de> DeserializeSeed<'de> for Field {
    type Value = Summary;

    fn deserialize<D: Deserializer<'de>>(self, de: D) -> Result<Summary, D::Error> {
        de.deserialize_any(self)
    }
}

impl<'de> Visitor<'de> for Field {
    type Value = Summary;

    fn expecting(&self, f: &mut fmt::Formatter) -> fmt::Result {
        f.write_str("a stream JSON value")
    }

    fn visit_unit<E>(self) -> Result<Summary, E> {
        Ok(Summary::default())
    }

    fn visit_bool<E>(self, _: bool) -> Result<Summary, E> {
        Ok(Summary::default())
    }

    // Leave visit_f64 unsupported: serde_json also uses it for exponents and integer overflow.
    fn visit_i64<E>(self, _: i64) -> Result<Summary, E> {
        Ok(Summary::default())
    }

    fn visit_u64<E>(self, _: u64) -> Result<Summary, E> {
        Ok(Summary::default())
    }

    fn visit_str<E: Error>(self, s: &str) -> Result<Summary, E> {
        if !self.is_type {
            let text = !s.trim().is_empty();
            return Ok(Summary {
                text,
                nonempty: text,
                ..Summary::default()
            });
        }
        if !s.is_ascii() {
            return Err(E::custom("non-ASCII event type"));
        }
        let event = lowercase(s);
        Ok(Summary {
            bits: if visible_event(&event) { CONTENT } else { 0 },
            reasoning_type: event.contains("reasoning") || event.contains("thinking"),
            ..Summary::default()
        })
    }

    fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<Summary, A::Error> {
        let depth = self.enter_container::<A::Error>()?;
        let mut result = Summary::default();
        while let Some(item) = seq.next_element_seed(Field {
            depth,
            is_type: false,
        })? {
            result.nonempty = true;
            result.bits |= item.bits;
        }
        Ok(result)
    }

    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Summary, A::Error> {
        let depth = self.enter_container::<A::Error>()?;
        let mut keys = [""; MAX_KEYS];
        let mut count = 0;
        let mut result = Summary::default();
        let mut delta = false;
        let mut reasoning_event = false;

        // Borrowed keys reject escapes. Go keeps the last value of each exact key,
        // so a duplicate anywhere invalidates the accumulated bits for the frame.
        while let Some(key) = map.next_key::<&str>()? {
            if count == keys.len() || !key.is_ascii() {
                return Err(A::Error::custom("unsupported stream object"));
            }
            keys[count] = key;
            count += 1;
            let child = map.next_value_seed(Field {
                depth,
                is_type: key == "type",
            })?;
            result.bits |= child.bits;
            reasoning_event |= child.reasoning_type;
            if !child.nonempty {
                continue;
            }
            match lowercase(key).as_ref() {
                "audio"
                | "inline_data"
                | "inlinedata"
                | "functioncall"
                | "function_call"
                | "executable_code"
                | "executablecode"
                | "code_execution_result"
                | "tool_calls"
                | "tool_call"
                | "output" => result.bits |= CONTENT,
                "delta" if child.text => delta = true,
                "reasoning_content" | "reasoning" | "thinking" | "reasoning_text"
                | "summary_text"
                    if child.text =>
                {
                    result.bits |= REASONING
                }
                "content" | "text" | "answer" | "output_text" | "transcript" | "arguments"
                | "partial_json" | "input_text" | "partial_image_b64" | "b64_json" | "url"
                | "result" | "args"
                    if child.text =>
                {
                    result.bits |= CONTENT
                }
                _ => {}
            }
        }
        let keys = &mut keys[..count];
        keys.sort_unstable();
        if keys.windows(2).any(|pair| pair[0] == pair[1]) {
            return Err(A::Error::custom("duplicate stream key"));
        }
        if delta {
            result.bits |= if reasoning_event { REASONING } else { CONTENT };
        }
        result.nonempty = count != 0;
        Ok(result)
    }
}

#[cfg(test)]
mod tests {
    fn visibility(frame: &[u8]) -> i32 {
        unsafe { crate::newapi_stream_visibility(frame.as_ptr(), frame.len()) }
    }

    #[test]
    fn classifies_provider_frames() {
        for (json, expected) in [
            (
                r#"{"choices":[{"delta":{"role":"assistant"},"finish_reason":null}],"usage":{"total_tokens":12}}"#,
                0,
            ),
            (
                r#"{"choices":[{"delta":{"content":"你好","reasoning_content":"plan"}}]}"#,
                3,
            ),
            (
                r#"{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"lookup"}}]}}]}"#,
                1,
            ),
            (
                r#"{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"plan"}}"#,
                2,
            ),
            (
                r#"{"type":"content_block_start","content_block":{"type":"tool_use"}}"#,
                1,
            ),
            (
                r#"{"type":"response.completed","response":{"output":[{"type":"message"}]}}"#,
                1,
            ),
            (
                r#"{"candidates":[{"content":{"parts":[{"inlineData":{"data":"img"}}]}}]}"#,
                1,
            ),
            (
                r#"{"candidates":[{"content":{"parts":[{"functionCall":{"name":"get"}}]}}]}"#,
                1,
            ),
            (
                r#"[[{"partial_json":"{\"foo\":"}],[{"Summary_Text":"\uD83D\uDE00"}]]"#,
                3,
            ),
        ] {
            assert_eq!(visibility(json.as_bytes()), expected, "{json}");
        }
    }

    #[test]
    fn delta_uses_only_the_sibling_lowercase_type_in_either_order() {
        for (json, expected) in [
            (
                r#"{"type":"response.reasoning_summary_text.delta","delta":"plan"}"#,
                2,
            ),
            (r#"{"DELTA":"plan","type":"x.THINKING.delta"}"#, 2),
            (r#"{"Type":"reasoning","Delta":"a"}"#, 1),
            (r#"{"delta":"a","child":{"type":"reasoning"}}"#, 1),
            (r#"{"type":"reasoning","child":{"delta":"a"}}"#, 1),
            (r#"{"type":"thinking","delta":"\u0085\u3000\t"}"#, 0),
            (
                r#"{"type":"thinking","delta":"a","DELTA":"","Text":"b","text":""}"#,
                3,
            ),
        ] {
            assert_eq!(visibility(json.as_bytes()), expected, "{json}");
        }
    }

    #[test]
    fn distinguishes_collections_text_and_visible_events() {
        for (json, expected) in [
            (
                r#"["bare",{"text":["a"],"args":{"x":1},"audio":{},"output":[],"tool_call":true}]"#,
                0,
            ),
            (r#"{"audio":[null]}"#, 1),
            (r#"{"tool_call":"call"}"#, 1),
            (r#"{"function_call":"\u00a0\n","content":"　"}"#, 0),
            (r#"{"output":{"reasoning":"plan"}}"#, 3),
            (r#"{"type":"MCP_APPROVAL_REQUEST"}"#, 1),
            (r#"{"type":"response.image_edit.partial_image.chunk"}"#, 1),
            (r#"{"type":"response.image_generation.completed"}"#, 1),
            (
                r#"[{"type":"response.tool_use"},{"type":"image_edit.done"},{"TYPE":"tool_use"}]"#,
                0,
            ),
        ] {
            assert_eq!(visibility(json.as_bytes()), expected, "{json}");
        }
    }

    #[test]
    fn falls_back_for_the_whole_frame_even_after_both_bits() {
        for json in [
            "",
            "not-json",
            r#"{"text":"x","thinking":"y"}{}"#,
            r#"{"text":"x","thinking":"y","unknown":[true,]}"#,
            r#"{"text":"x","thinking":"y","unknown":"\ud800"}"#,
            r#"{"text":"x","thinking":"y","unknown":{"a":1,"b":2,"a":null}}"#,
            r#"{"delta":"x","type":"thinking","type":"text"}"#,
            r#"{"te\u0078t":"abc"}"#,
            r#"{"内容":"x"}"#,
            r#"{"type":"思考"}"#,
        ] {
            assert_eq!(visibility(json.as_bytes()), -1, "{json}");
        }
        assert_eq!(
            visibility(b"{\"text\":\"x\",\"thinking\":\"y\",\"other\":\"\xff\"}"),
            -1
        );
        for number in [
            "1.2",
            "1e0",
            "1e999",
            "18446744073709551616",
            "-9223372036854775809",
            "01",
        ] {
            let json = format!(r#"{{"text":"x","thinking":"y","unknown":{number}}}"#);
            assert_eq!(visibility(json.as_bytes()), -1, "{json}");
        }
    }

    #[test]
    fn counts_arrays_and_objects_toward_one_depth_limit() {
        // 12 array/object pairs reach the limit. Only a scalar still fits.
        let start = r#"[{"child":"#.repeat(12);
        let end = "}]".repeat(12);
        for (child, expected) in [("null", 3), ("[]", -1), ("{}", -1)] {
            let json = format!(r#"{start}{child},"text":"a","thinking":"b"{end}"#);
            assert_eq!(visibility(json.as_bytes()), expected, "{json}");
        }
    }

    #[test]
    fn falls_back_when_the_object_exceeds_the_key_budget() {
        let fields = (0..23)
            .map(|i| format!(r#""{i}":null"#))
            .collect::<Vec<_>>()
            .join(",");
        let full = format!(r#"{{"text":"x",{fields}}}"#);
        let wide = format!(r#"{{"text":"x",{fields},"extra":null}}"#);
        assert_eq!(visibility(full.as_bytes()), 1);
        assert_eq!(visibility(wide.as_bytes()), -1);
    }
}
