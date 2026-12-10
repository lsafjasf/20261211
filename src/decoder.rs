use crate::budget::{Budgets, Spend};
use crate::error::DecodeError;
use crate::value::Value;

const TAG_INT: u8 = 0x00;
const TAG_BYTES: u8 = 0x01;
const TAG_MESSAGE: u8 = 0x02;

/// Decode `input` as one message body, enforcing all three budgets.
///
/// The decode is fail-fast: the first budget violation or structural
/// defect aborts immediately, so hostile input is rejected in
/// microseconds regardless of its declared size.
pub fn decode(input: &[u8], budgets: Budgets) -> Result<Value, DecodeError> {
    if input.len() as u64 > budgets.max_bytes {
        return Err(DecodeError::ByteLimit);
    }
    decode_impl::<true>(input, budgets)
}

/// Decode without budget enforcement. Used as the baseline for
/// throughput comparisons; the checks compile away entirely.
pub fn decode_unchecked(input: &[u8]) -> Result<Value, DecodeError> {
    decode_impl::<false>(input, Budgets::unlimited())
}

struct Frame {
    end: usize,
    items: Vec<Value>,
}

fn decode_impl<const ENFORCE: bool>(
    input: &[u8],
    budgets: Budgets,
) -> Result<Value, DecodeError> {
    let mut spend = Spend::new();
    let mut stack: Vec<Frame> = vec![Frame {
        end: input.len(),
        items: Vec::new(),
    }];
    let mut pos: usize = 0;

    while let Some(frame) = stack.last_mut() {
        if pos >= frame.end {
            if pos > frame.end {
                return Err(DecodeError::Truncated);
            }
            let done = stack.pop().expect("non-empty");
            let value = Value::Message(done.items);
            match stack.last_mut() {
                Some(parent) => parent.items.push(value),
                None => return Ok(value),
            }
            continue;
        }

        let tag = input[pos];
        pos += 1;
        spend.bytes += 1;

        let value = match tag {
            TAG_INT => {
                let (n, width) = read_varint(input, pos, frame.end)?;
                pos += width;
                spend.bytes += width as u64;
                Value::Int(n)
            }
            TAG_BYTES => {
                let (len, width) = read_varint(input, pos, frame.end)?;
                pos += width;
                let len = len as usize;
                if len > frame.end - pos {
                    return Err(DecodeError::Truncated);
                }
                let bytes = input[pos..pos + len].to_vec();
                pos += len;
                spend.bytes += (width + len) as u64;
                Value::Bytes(bytes)
            }
            TAG_MESSAGE => {
                let (len, width) = read_varint(input, pos, frame.end)?;
                pos += width;
                let len = len as usize;
                if len > frame.end - pos {
                    return Err(DecodeError::Truncated);
                }
                spend.bytes += width as u64;
                if ENFORCE {
                    spend.elements += 1;
                    if spend.elements > budgets.max_elements {
                        return Err(DecodeError::ElementLimit);
                    }
                    if stack.len() as u32 + 1 > budgets.max_depth {
                        return Err(DecodeError::DepthLimit);
                    }
                    if spend.bytes > budgets.max_bytes {
                        return Err(DecodeError::ByteLimit);
                    }
                }
                stack.push(Frame {
                    end: pos + len,
                    items: Vec::new(),
                });
                continue;
            }
            _ => return Err(DecodeError::Malformed),
        };

        if ENFORCE {
            spend.elements += 1;
            if spend.elements > budgets.max_elements {
                return Err(DecodeError::ElementLimit);
            }
            if spend.bytes > budgets.max_bytes {
                return Err(DecodeError::ByteLimit);
            }
        }
        frame.items.push(value);
    }

    // Unreachable: the root frame always returns from inside the loop.
    Err(DecodeError::Malformed)
}

/// Read a LEB128 varint starting at `pos`, not past `end`.
/// Returns (value, byte width).
fn read_varint(input: &[u8], mut pos: usize, end: usize) -> Result<(u64, usize), DecodeError> {
    let start = pos;
    let mut value: u64 = 0;
    let mut shift: u32 = 0;
    loop {
        if pos >= end {
            return Err(DecodeError::Truncated);
        }
        let byte = input[pos];
        pos += 1;
        if shift == 63 && byte > 1 {
            return Err(DecodeError::Malformed);
        }
        value |= ((byte & 0x7f) as u64) << shift;
        if byte & 0x80 == 0 {
            return Ok((value, pos - start));
        }
        shift += 7;
        if shift > 63 {
            return Err(DecodeError::Malformed);
        }
    }
}

/// Encode a root message into the wire format: the concatenation of its
/// items, with no tag/length wrapper of its own. Used by tests and
/// benchmarks to build samples; `decode(&encode(v)) == v` holds when
/// `v` is a `Value::Message`.
pub fn encode(root: &Value) -> Vec<u8> {
    let mut out = Vec::new();
    match root {
        Value::Message(items) => encode_items(items, &mut out),
        other => encode_items(core::slice::from_ref(other), &mut out),
    }
    out
}

fn encode_items(items: &[Value], out: &mut Vec<u8>) {
    for item in items {
        match item {
            Value::Int(n) => {
                out.push(TAG_INT);
                write_varint(*n, out);
            }
            Value::Bytes(bytes) => {
                out.push(TAG_BYTES);
                write_varint(bytes.len() as u64, out);
                out.extend_from_slice(bytes);
            }
            Value::Message(children) => {
                out.push(TAG_MESSAGE);
                let mut body = Vec::new();
                encode_items(children, &mut body);
                write_varint(body.len() as u64, out);
                out.extend_from_slice(&body);
            }
        }
    }
}

fn write_varint(mut value: u64, out: &mut Vec<u8>) {
    loop {
        let byte = (value & 0x7f) as u8;
        value >>= 7;
        if value == 0 {
            out.push(byte);
            return;
        }
        out.push(byte | 0x80);
    }
}
