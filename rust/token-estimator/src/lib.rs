use std::{slice, str};

mod bpe;
mod chat_delta;
mod request_route;
mod stream_visibility;

/// Returns the stream flag (0 or 1) and half-open model and group byte ranges
/// (empty: 0, 0), or -1 without writing on fallback.
///
/// # Safety
/// `data` must point to `len` immutable bytes in one allocation. `spans` must
/// point to four aligned, exclusively writable `usize`s. Neither is retained.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn newapi_request_route(
    data: *const u8,
    len: usize,
    spans: *mut usize,
) -> i32 {
    if data.is_null() || len == 0 || len > isize::MAX as usize || spans.is_null() {
        return -1;
    }
    let body = unsafe { slice::from_raw_parts(data, len) };
    let Some((stream, ranges)) = request_route::parse(body) else {
        return -1;
    };
    unsafe { spans.cast::<[usize; 4]>().write(ranges) };
    i32::from(stream)
}

/// Returns the visibility bits and writes half-open byte ranges for content
/// and reasoning (empty: 0, 0), or returns -1 without writing on fallback.
///
/// # Safety
/// `data` must point to `len` immutable bytes in one allocation. `spans` must
/// point to four aligned, exclusively writable `usize`s. Neither is retained.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn newapi_chat_delta(data: *const u8, len: usize, spans: *mut usize) -> i32 {
    if data.is_null() || len == 0 || len > isize::MAX as usize || spans.is_null() {
        return -1;
    }
    let frame = unsafe { slice::from_raw_parts(data, len) };
    let Ok((bits, ranges)) = chat_delta::parse(frame) else {
        return -1;
    };
    unsafe { spans.cast::<[usize; 4]>().write(ranges) };
    bits
}

/// Returns bits for missing service_tier (1), system_fingerprint (2), logprobs
/// (4), refusal (8) and an empty delta (16), or -1 without writing on fallback.
/// Writes the quoted id range (half-open, absent: 0, 0), then the delta and
/// choice closing brace offsets. The root closes at `len - 1`.
///
/// # Safety
/// `data` must point to `len` immutable bytes in one allocation. `spans` must
/// point to four aligned, exclusively writable `usize`s. Neither is retained.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn newapi_chat_edits(data: *const u8, len: usize, spans: *mut usize) -> i32 {
    if data.is_null() || len == 0 || len > isize::MAX as usize || spans.is_null() {
        return -1;
    }
    let frame = unsafe { slice::from_raw_parts(data, len) };
    let Some((bits, ranges)) = chat_delta::edits(frame) else {
        return -1;
    };
    unsafe { spans.cast::<[usize; 4]>().write(ranges) };
    bits
}

/// Returns content (1) and reasoning (2) bits, or -1 for Go to reclassify the frame.
///
/// # Safety
/// `data` must point to `len` readable bytes in one allocation, unchanged for
/// the duration of this call. No reference to the frame is retained.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn newapi_stream_visibility(data: *const u8, len: usize) -> i32 {
    if data.is_null() || len == 0 || len > isize::MAX as usize {
        return -1;
    }
    let frame = unsafe { slice::from_raw_parts(data, len) };
    stream_visibility::classify(frame).unwrap_or(-1)
}

// The two classes that merge across adjacent characters and chunk boundaries.
const WORD: u8 = 1;
const NUMBER: u8 = 2;

fn scan(
    text: &[u8],
    classes: &[u8],
    weights: &[f64],
    mut sum: f64,
    mut word: u8,
) -> Option<(f64, u8)> {
    for ch in str::from_utf8(text).ok()?.chars() {
        let class = *classes.get(ch as usize)?;
        if matches!(class, WORD | NUMBER) {
            if word == class {
                continue;
            }
            word = class;
        } else {
            word = 0;
        }
        sum += weights.get(class as usize)?;
    }
    Some((sum, word))
}

/// Returns the last word class, or -1 with `sum` unchanged for Go to retry.
///
/// # Safety
/// All buffers must be non-null, aligned, and valid for their respective
/// element counts during the call. `sum` must be exclusively writable.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn newapi_token_scan(
    text: *const u8,
    len: usize,
    classes: *const u8,
    class_count: usize,
    weights: *const f64,
    weight_count: usize,
    sum: *mut f64,
    word: u8,
) -> i32 {
    let (text, classes, weights, sum) = unsafe {
        (
            slice::from_raw_parts(text, len),
            slice::from_raw_parts(classes, class_count),
            slice::from_raw_parts(weights, weight_count),
            &mut *sum,
        )
    };
    let Some((next, word)) = scan(text, classes, weights, *sum, word) else {
        return -1;
    };
    *sum = next;
    i32::from(word)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn merges_runs_across_chunks_but_counts_each_separator() {
        let mut classes = [0; 128];
        classes[b'a' as usize] = WORD;
        classes[b'1' as usize] = NUMBER;
        let weights = [0.25, 1.0, 2.0];
        let first = scan(b"aa1", &classes, &weights, 0.0, 0).unwrap();
        assert_eq!(first, (3.0, NUMBER));
        assert_eq!(
            scan(b"11a..a", &classes, &weights, first.0, first.1),
            Some((5.5, WORD))
        );
    }
}
