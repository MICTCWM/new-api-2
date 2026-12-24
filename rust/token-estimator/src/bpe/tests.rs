use super::*;

fn ranks(pairs: &[&[u8]]) -> Ranks {
    let mut data = Vec::new();
    for byte in 0..=u8::MAX {
        data.extend([1, byte]);
    }
    for pair in pairs {
        data.push(pair.len() as u8);
        data.extend_from_slice(pair);
    }
    read_ranks(&data, 256 + pairs.len()).unwrap()
}

// Reference the Go codec's full left-to-right rescan after every merge.
fn reference(piece: &[u8], ranks: &Ranks) -> usize {
    let mut offsets: Vec<_> = (0..=piece.len()).collect();
    while let Some((_, i)) = offsets
        .windows(3)
        .enumerate()
        .filter_map(|(i, w)| ranks.get(&piece[w[0]..w[2]]).map(|rank| (*rank, i)))
        .min()
    {
        offsets.remove(i + 1);
    }
    offsets.len() - 1
}

#[test]
fn both_paths_match_leftmost_minimum_including_stale_pairs_and_raw_bytes() {
    let vocab = ranks(&[
        b"aa",
        b"ab",
        b"ba",
        b"aab",
        b"bba",
        b"bb",
        b"aaaa",
        b"\xff\0",
        b"\0\xe4",
        b"\xe4\xb8",
        b"\xe4\xb8\xad",
    ]);
    let mut scratch = Scratch::default();
    for sample in [
        b"aaab".as_slice(),
        b"bbaaaaabbabababbaa",
        b"\xff\0\xe4\xb8\xad",
        b"aaaaaaabaababbaaa",
    ] {
        let piece = sample.repeat(19);
        let want = reference(&piece, &vocab);
        assert_eq!(scratch.merge(&piece, &vocab), Some(want));
        assert_eq!(scratch.long_piece(&piece, &vocab), Some(want));
    }
}

#[test]
fn long_match_keeps_merges_across_every_possible_window_boundary() {
    let vocab = ranks(&[b"ab", b"abc"]);
    let piece = b"abc".repeat(HEAP_LIMIT + 1);
    assert_eq!(
        Scratch::default().long_piece(&piece, &vocab),
        Some(HEAP_LIMIT + 1)
    );
}

#[test]
fn malformed_tables_and_missing_initialization_fail_closed() {
    assert!(read_ranks(&[1, 0xff, 1, 0xff], 2).is_none());
    assert!(read_ranks(&[1, 0xff, 1], 2).is_none());
    assert!(read_ranks(&[1, 0xff, 1], 1).is_none());
    assert_eq!(unsafe { newapi_bpe_init(CL100K, std::ptr::null(), 0) }, 0);
    assert_eq!(
        unsafe { newapi_bpe_count(0, std::ptr::null(), 0, std::ptr::null(), 0) },
        -1
    );
}

#[test]
fn split_order_case_backtracking_contractions_and_whitespace() {
    let mut classes = vec![0u16; 0x4e2e];
    for byte in 0..=127u8 {
        let bits = match byte {
            b'A'..=b'Z' => 1,
            b'a'..=b'z' => 2,
            b'0'..=b'9' => 8,
            b' ' | b'\r' | b'\n' | b'\t' => 16,
            _ => 0,
        };
        classes[byte as usize] = bits | u16::from(byte.to_ascii_lowercase()) << 8;
    }
    classes['中' as usize] = 3;
    classes['\u{301}' as usize] = 4;
    let text = "中ABC fooBar'LL 12345!\r\n/\t \t\u{301}ABC";
    for (o200k, expected) in [
        (
            true,
            vec![
                "中",
                "ABC",
                " foo",
                "Bar'LL",
                " ",
                "123",
                "45",
                "!\r\n/",
                "\t ",
                "\t\u{301}",
                "ABC",
            ],
        ),
        (
            false,
            vec![
                "中ABC",
                " fooBar",
                "'LL",
                " ",
                "123",
                "45",
                "!\r\n",
                "/",
                "\t ",
                "\t",
                "\u{301}ABC",
            ],
        ),
    ] {
        let splitter = Splitter {
            classes: &classes,
            o200k,
        };
        let mut rest = text;
        for want in expected {
            let (piece, next) = rest.split_at(splitter.next_len(rest).unwrap());
            assert_eq!(piece, want);
            rest = next;
        }
        assert!(rest.is_empty());
    }
}
