#!/usr/bin/env bash
set -u

blockdec=$1
tmp_dir=$(mktemp -d)
trap 'rm -rf "$tmp_dir"' EXIT

fail() {
    echo "cli test failed: $*" >&2
    exit 1
}

printf 'BLK1\x06\x00\x00\x00\x05\x00\x00\x00\x50hello\xff\xff\xff\xff' \
    >"$tmp_dir/legal.blk1"
"$blockdec" "$tmp_dir/legal.blk1" - >"$tmp_dir/out" 2>"$tmp_dir/err"
[[ $(cat "$tmp_dir/out") == "hello" ]] || fail "literal decode"
grep -q 'accepted=1 rejected=0' "$tmp_dir/err" || fail "legal stats"

printf 'BLK1\x09\x00\x00\x00\x08\x00\x00\x00\x80abcdefgh' \
    >"$tmp_dir/cross.blk1"
printf '\x04\x00\x00\x00\x04\x00\x00\x00\x00\x04\x00\x00' \
    >>"$tmp_dir/cross.blk1"
printf '\xff\xff\xff\xff' >>"$tmp_dir/cross.blk1"
"$blockdec" "$tmp_dir/cross.blk1" - >"$tmp_dir/out" 2>"$tmp_dir/err"
[[ $(cat "$tmp_dir/out") == "abcdefghefgh" ]] || fail "cross-block decode"

set +e
"$blockdec" --block-local "$tmp_dir/cross.blk1" - \
    >"$tmp_dir/out" 2>"$tmp_dir/err"
status=$?
set -e
[[ $status -eq 2 ]] || fail "block-local exit status: $status"
[[ $(cat "$tmp_dir/out") == "abcdefgh" ]] || fail "block-local output"
grep -q 'distance_beyond_history' "$tmp_dir/err" ||
    fail "block-local diagnostic"

printf 'BLK1\x0a\x00\x00\x00\x05\x00\x00\x00\x50hel\xff\xff\xff\xff' \
    >"$tmp_dir/truncated.blk1"
set +e
"$blockdec" --validate "$tmp_dir/truncated.blk1" \
    >"$tmp_dir/out" 2>"$tmp_dir/err"
status=$?
set -e
[[ $status -eq 3 ]] || fail "truncated exit status: $status"
grep -q 'truncated_payload' "$tmp_dir/err" ||
    fail "truncated payload diagnostic"

echo "cli tests passed"
