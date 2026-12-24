mod split;
#[cfg(test)]
mod tests;

use split::Splitter;
use std::{
    cmp::Reverse,
    collections::{BinaryHeap, HashMap},
    slice, str,
    sync::OnceLock,
};

const CL100K: u8 = 1;
const O200K: u8 = 2;
const MAX_TOKEN: usize = 128;
const HEAP_LIMIT: usize = 8192;
const NONE: u32 = u32::MAX;

type Ranks = HashMap<Vec<u8>, u32>;
static CL: OnceLock<Ranks> = OnceLock::new();
static O: OnceLock<Ranks> = OnceLock::new();

fn vocabulary(encoding: u8) -> Option<(&'static OnceLock<Ranks>, usize)> {
    match encoding {
        CL100K => Some((&CL, 100256)),
        O200K => Some((&O, 199998)),
        _ => None,
    }
}

fn read_ranks(mut data: &[u8], size: usize) -> Option<Ranks> {
    let mut ranks = Ranks::new();
    ranks.try_reserve(size).ok()?;
    for rank in 0..size {
        let (&len, rest) = data.split_first()?;
        let len = usize::from(len);
        if !(1..=MAX_TOKEN).contains(&len) || (rank < 256) != (len == 1) {
            return None;
        }
        let mut key = Vec::new();
        key.try_reserve_exact(len).ok()?;
        key.extend_from_slice(rest.get(..len)?);
        if ranks.insert(key, rank as u32).is_some() {
            return None;
        }
        data = rest.get(len..)?;
    }
    data.is_empty().then_some(ranks)
}

/// # Safety
/// `data` must be readable and immutable for `len` bytes during the call.
/// Only the copied, validated vocabulary is retained.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn newapi_bpe_init(encoding: u8, data: *const u8, len: usize) -> i32 {
    let Some((slot, size)) = vocabulary(encoding) else {
        return 0;
    };
    if data.is_null() || len == 0 || len > size * (MAX_TOKEN + 1) {
        return 0;
    }
    let Some(ranks) = read_ranks(unsafe { slice::from_raw_parts(data, len) }, size) else {
        return 0;
    };
    i32::from(slot.set(ranks).is_ok())
}

/// Returns -1 for Go to count the entire input again.
///
/// # Safety
/// Both buffers must be aligned, readable and immutable for their element
/// counts during this call. Neither is retained.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn newapi_bpe_count(
    encoding: u8,
    text: *const u8,
    len: usize,
    classes: *const u16,
    class_count: usize,
) -> isize {
    if text.is_null()
        || len == 0
        || len > isize::MAX as usize
        || classes.is_null()
        || class_count != char::MAX as usize + 1
    {
        return -1;
    }
    let Some(ranks) = vocabulary(encoding).and_then(|(slot, _)| slot.get()) else {
        return -1;
    };
    let Ok(text) = str::from_utf8(unsafe { slice::from_raw_parts(text, len) }) else {
        return -1;
    };
    let splitter = Splitter {
        classes: unsafe { slice::from_raw_parts(classes, class_count) },
        o200k: encoding == O200K,
    };
    count(text, ranks, splitter).map_or(-1, |n| n as isize)
}

fn count(mut text: &str, ranks: &Ranks, splitter: Splitter<'_>) -> Option<usize> {
    let mut scratch = Scratch::default();
    let mut total = 0usize;
    while !text.is_empty() {
        let len = splitter.next_len(text)?;
        let piece = text.as_bytes().get(..len)?;
        let n = if len <= MAX_TOKEN && ranks.contains_key(piece) {
            1
        } else if len <= HEAP_LIMIT {
            scratch.merge(piece, ranks)?
        } else {
            scratch.long_piece(piece, ranks)?
        };
        total = total.checked_add(n)?;
        text = text.get(len..)?;
    }
    Some(total)
}

struct Part {
    prev: u32,
    next: u32,
    rank: u32,
}

#[derive(Default)]
struct Scratch {
    parts: Vec<Part>,
    queue: BinaryHeap<Reverse<(u32, u32)>>,
}

impl Scratch {
    fn update(&mut self, piece: &[u8], ranks: &Ranks, start: u32) -> Option<()> {
        let right = self.parts.get(start as usize)?.next;
        let mut rank = NONE;
        if let Some(part) = self.parts.get(right as usize) {
            let pair = piece.get(start as usize..part.next as usize)?;
            if pair.len() <= MAX_TOKEN {
                if let Some(&r) = ranks.get(pair) {
                    rank = r;
                    self.queue.push(Reverse((rank, start)));
                }
            }
        }
        self.parts.get_mut(start as usize)?.rank = rank;
        Some(())
    }

    // The heap orders by (rank, original byte offset), including ties.
    // Only the two pairs adjoining the removed boundary can change rank.
    fn merge(&mut self, piece: &[u8], ranks: &Ranks) -> Option<usize> {
        let mut count = piece.len();
        if count == 0 || count > HEAP_LIMIT {
            return None;
        }
        self.parts.clear();
        self.queue.clear();
        self.parts.try_reserve(count).ok()?;
        // At most n initial pushes, then each pop adds at most two, for
        // at most n-1 successful merges. Reserve before all infallible pushes.
        self.queue.try_reserve(2 * count).ok()?;
        for i in 0..count as u32 {
            self.parts.push(Part {
                prev: i.wrapping_sub(1),
                next: i + 1,
                rank: NONE,
            });
        }
        for i in 0..count as u32 - 1 {
            self.update(piece, ranks, i)?;
        }
        while let Some(Reverse((rank, start))) = self.queue.pop() {
            let left = self.parts.get(start as usize)?;
            if left.rank != rank {
                continue; // removed or superseded
            }
            let (prev, removed) = (left.prev, left.next);
            let right = self.parts.get_mut(removed as usize)?;
            right.rank = NONE;
            let next = right.next;
            self.parts.get_mut(start as usize)?.next = next;
            if let Some(after) = self.parts.get_mut(next as usize) {
                after.prev = start;
            }
            count = count.checked_sub(1)?;
            self.update(piece, ranks, start)?;
            if prev != NONE {
                self.update(piece, ranks, prev)?;
            }
        }
        Some(count)
    }

    // Bounded prefix DP for a single arbitrarily long regex match. If the
    // last token is Y, the preceding prefix must tokenize independently:
    // no merge ever crossed that boundary. Conversely, appending Y to a
    // prefix ending in X is valid iff raw BPE(XY) produces exactly X | Y.
    // Until a first crossing, projecting the global (rank, offset) order onto
    // these two tokens preserves every local choice. Try all possible Y and
    // retain just the last MAX_TOKEN prefix states, never split at a fixed cut.
    fn long_piece(&mut self, piece: &[u8], ranks: &Ranks) -> Option<usize> {
        const CACHE_LIMIT: usize = 4096;
        #[derive(Clone, Copy)]
        struct Prefix {
            count: usize,
            last_len: usize,
        }
        let mut prefixes = [Prefix {
            count: 0,
            last_len: 0,
        }; MAX_TOKEN];
        // Different splits (especially runs of spaces) often query the same
        // bytes. Borrow keys only within this match, and memoize the actual cut.
        let mut cuts = HashMap::new();
        cuts.try_reserve(CACHE_LIMIT).ok()?;
        for end in 1..=piece.len() {
            let mut found = None;
            // Try growing the previous token first, then check every suffix.
            let guess = (prefixes[(end - 1) % MAX_TOKEN].last_len + 1).min(MAX_TOKEN);
            for len in std::iter::once(guess).chain(1..=MAX_TOKEN.min(end)) {
                let split = end.checked_sub(len)?;
                if !ranks.contains_key(piece.get(split..end)?) {
                    continue;
                }
                let prev = prefixes[split % MAX_TOKEN];
                let pair = piece.get(split.checked_sub(prev.last_len)?..end)?;
                let cut = if let Some(&cut) = cuts.get(pair) {
                    cut
                } else {
                    // The whole-piece vocabulary shortcut applies only to
                    // complete regex matches, not intermediate candidates.
                    let cut = match self.merge(pair, ranks)? {
                        1 => Some(0),
                        2 => Some(self.parts.first()?.next as usize),
                        _ => None,
                    };
                    if cuts.len() == CACHE_LIMIT {
                        cuts.clear();
                    }
                    cuts.insert(pair, cut);
                    cut
                };
                if cut == Some(prev.last_len) {
                    found = Some(Prefix {
                        count: prev.count + 1,
                        last_len: len,
                    });
                    break;
                }
            }
            prefixes[end % MAX_TOKEN] = found?;
        }
        Some(prefixes[piece.len() % MAX_TOKEN].count)
    }
}
