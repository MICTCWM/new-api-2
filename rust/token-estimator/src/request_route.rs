use serde_core::de::{Deserializer, IgnoredAny, MapAccess, Visitor};
use std::fmt;

pub(super) fn parse(body: &[u8]) -> Option<(bool, [usize; 4])> {
    let mut json = serde_json::Deserializer::from_slice(body);
    let (model, group, stream) = json.deserialize_map(Route).ok()?;
    json.end().ok()?;

    let span = |s: &str| {
        if s.is_empty() {
            return Some((0, 0));
        }
        let start = s.as_ptr().addr().checked_sub(body.as_ptr().addr())?;
        Some((start, start.checked_add(s.len())?))
    };
    let (ms, me) = span(model)?;
    let (gs, ge) = span(group)?;
    Some((stream, [ms, me, gs, ge]))
}

struct Route;

impl<'de> Visitor<'de> for Route {
    type Value = (&'de str, &'de str, bool);

    fn expecting(&self, f: &mut fmt::Formatter) -> fmt::Result {
        f.write_str("a JSON request object")
    }

    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
        // First occurrence wins, including null. Borrowed strings reject escapes;
        // leave those and non-boolean stream coercion to gjson.
        let mut model: Option<Option<&str>> = None;
        let mut group: Option<Option<&str>> = None;
        let mut stream: Option<Option<bool>> = None;
        while let Some(key) = map.next_key::<&str>()? {
            match key {
                "model" if model.is_none() => model = Some(map.next_value()?),
                "group" if group.is_none() => group = Some(map.next_value()?),
                "stream" if stream.is_none() => stream = Some(map.next_value()?),
                _ => {
                    // serde_json validates skipped values iteratively, without
                    // decoding message strings or recursing on nested containers.
                    map.next_value::<IgnoredAny>()?;
                }
            }
        }
        Ok((
            model.flatten().unwrap_or_default(),
            group.flatten().unwrap_or_default(),
            stream.flatten().unwrap_or_default(),
        ))
    }
}

#[cfg(test)]
mod tests {
    use crate::newapi_request_route;

    const UNTOUCHED: [usize; 4] = [11, 22, 33, 44];

    fn route(body: &[u8]) -> (i32, [usize; 4]) {
        let mut spans = UNTOUCHED;
        let flag = unsafe { newapi_request_route(body.as_ptr(), body.len(), spans.as_mut_ptr()) };
        (flag, spans)
    }

    #[test]
    fn takes_first_top_level_values_including_null() {
        let body = r#" {"stream":true,"messages":[{"model":"inner","content":"\"}\\\n","stream":false}],
            "group":"组","model":"模型-x","stream":[],"model":42,"group":"later"} "#;
        let (flag, [ms, me, gs, ge]) = route(body.as_bytes());
        assert_eq!(flag, 1);
        assert_eq!(&body[ms..me], "模型-x");
        assert_eq!(&body[gs..ge], "组");
        assert_eq!(
            route(br#"{"model":null,"model":"later","group":"","stream":null,"stream":true}"#),
            (0, [0; 4])
        );
    }

    #[test]
    fn skips_deep_values_without_recursive_descent() {
        let body = format!(
            r#"{{"messages":{}0{},"stream":true}}"#,
            "[".repeat(8192),
            "]".repeat(8192)
        );
        assert_eq!(route(body.as_bytes()), (1, [0; 4]));
    }

    #[test]
    fn falls_back_without_partial_output() {
        for body in [
            "",
            "[]",
            r#"{"model":"m"}{}"#,
            r#"{"model":"m","stream":true,"messages":[{"content":"\q"}]}"#,
            r#"{"model":"m","messages":[1e+]}"#,
            r#"{"messages":[{"a":true,}]}"#,
            r#"{"messages":[1,]}"#,
            r#"{"stream":false,"stream":[1}"#,
            r#"{"mo\u0064el":"m"}"#,
            r#"{"model":"a\nb"}"#,
            r#"{"group":1}"#,
            r#"{"stream":"true"}"#,
            r#"{"stream":1}"#,
        ] {
            assert_eq!(route(body.as_bytes()), (-1, UNTOUCHED), "{body}");
        }
    }
}
