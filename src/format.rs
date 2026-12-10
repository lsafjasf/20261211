use std::io::{self, Read};

use crate::error::{DecodeError, StreamError};
use crate::registry::{ExtensionKey, ExtensionRegistry};

pub const MAGIC: [u8; 4] = *b"VEXF";
pub const FORMAT_VERSION: u16 = 1;
pub const HEADER_LEN: usize = 12;
pub const EXTENSION_HEADER_LEN: usize = 10;
pub const DEFAULT_MAX_RECORD_BYTES: usize = 8 * 1024 * 1024;

/// Whether the parser can resolve an extension schema version.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ExtensionState {
    Known,
    Unknown,
}

/// One extension restored from a record, in wire order.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Extension<'a> {
    pub key: ExtensionKey,
    pub flags: u16,
    pub payload: &'a [u8],
    pub state: ExtensionState,
}

impl Extension<'_> {
    pub fn is_known(&self) -> bool {
        self.state == ExtensionState::Known
    }
}

/// A decoded record borrowing its input bytes.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Record<'a> {
    pub format_version: u16,
    pub flags: u16,
    pub core: &'a [u8],
    pub extensions: Vec<Extension<'a>>,
}

impl<'a> Record<'a> {
    pub fn known_count(&self) -> usize {
        self.extensions
            .iter()
            .filter(|extension| extension.is_known())
            .count()
    }

    pub fn unknown_count(&self) -> usize {
        self.extensions.len() - self.known_count()
    }
}

/// Decode one record with the default 8 MiB body limit.
pub fn decode_record<'a>(
    bytes: &'a [u8],
    registry: &ExtensionRegistry,
) -> Result<(Record<'a>, usize), DecodeError> {
    decode_record_with_limit(bytes, registry, DEFAULT_MAX_RECORD_BYTES)
}

/// Decode one record and return it together with the exact bytes consumed.
pub fn decode_record_with_limit<'a>(
    bytes: &'a [u8],
    registry: &ExtensionRegistry,
    max_record_bytes: usize,
) -> Result<(Record<'a>, usize), DecodeError> {
    if bytes.len() < MAGIC.len() {
        return Err(DecodeError::Truncated {
            needed: HEADER_LEN,
            available: bytes.len(),
        });
    }
    if bytes[..MAGIC.len()] != MAGIC {
        return Err(DecodeError::BadMagic);
    }
    if bytes.len() < HEADER_LEN {
        return Err(DecodeError::Truncated {
            needed: HEADER_LEN,
            available: bytes.len(),
        });
    }

    let format_version = u16::from_le_bytes([bytes[4], bytes[5]]);
    if format_version != FORMAT_VERSION {
        return Err(DecodeError::UnsupportedFormatVersion(format_version));
    }
    let flags = u16::from_le_bytes([bytes[6], bytes[7]]);
    let body_len = read_u32(&bytes[8..12]) as usize;
    check_body_limit(body_len, max_record_bytes)?;

    let total = HEADER_LEN
        .checked_add(body_len)
        .ok_or(DecodeError::RecordTooLarge {
            declared: body_len,
            limit: max_record_bytes,
        })?;
    if bytes.len() < total {
        return Err(DecodeError::Truncated {
            needed: total,
            available: bytes.len(),
        });
    }

    let body = &bytes[HEADER_LEN..total];
    let mut record = decode_body(body, format_version, flags, registry)?;
    record.format_version = format_version;
    Ok((record, total))
}

fn check_body_limit(body_len: usize, limit: usize) -> Result<(), DecodeError> {
    if body_len > limit {
        return Err(DecodeError::RecordTooLarge {
            declared: body_len,
            limit,
        });
    }
    Ok(())
}

fn decode_body<'a>(
    body: &'a [u8],
    format_version: u16,
    flags: u16,
    registry: &ExtensionRegistry,
) -> Result<Record<'a>, DecodeError> {
    if body.len() < 4 {
        return Err(DecodeError::Truncated {
            needed: 4,
            available: body.len(),
        });
    }

    let core_len = read_u32(&body[..4]) as usize;
    if core_len > body.len() - 4 {
        return Err(DecodeError::CoreLengthOutOfBounds {
            declared: core_len,
            body_len: body.len(),
        });
    }
    let core_end = 4 + core_len;
    let core = &body[4..core_end];
    let mut cursor = core_end;

    if body.len() - cursor < 4 {
        return Err(DecodeError::Truncated {
            needed: 4,
            available: body.len() - cursor,
        });
    }
    let extension_count = read_u32(&body[cursor..cursor + 4]) as usize;
    cursor += 4;
    let remaining = body.len() - cursor;
    if extension_count > remaining / EXTENSION_HEADER_LEN {
        return Err(DecodeError::ExtensionCountOutOfBounds {
            declared: extension_count as u32,
            body_len: body.len(),
        });
    }

    let mut extensions = Vec::with_capacity(extension_count);
    for index in 0..extension_count {
        if body.len() - cursor < EXTENSION_HEADER_LEN {
            return Err(DecodeError::TruncatedExtensionHeader {
                index,
                needed: EXTENSION_HEADER_LEN,
                available: body.len() - cursor,
            });
        }
        let header = &body[cursor..cursor + EXTENSION_HEADER_LEN];
        let id = u16::from_le_bytes([header[0], header[1]]);
        let version = u16::from_le_bytes([header[2], header[3]]);
        let extension_flags = u16::from_le_bytes([header[4], header[5]]);
        let payload_len = read_u32(&header[6..10]) as usize;
        cursor += EXTENSION_HEADER_LEN;

        let available = body.len() - cursor;
        if payload_len > available {
            return Err(DecodeError::ExtensionLengthOutOfBounds {
                index,
                declared: payload_len,
                available,
            });
        }
        let payload = &body[cursor..cursor + payload_len];
        cursor += payload_len;
        let key = ExtensionKey::new(id, version);
        extensions.push(Extension {
            key,
            flags: extension_flags,
            payload,
            state: if registry.is_known_key(key) {
                ExtensionState::Known
            } else {
                ExtensionState::Unknown
            },
        });
    }

    if cursor != body.len() {
        return Err(DecodeError::TrailingBodyBytes {
            remaining: body.len() - cursor,
        });
    }

    Ok(Record {
        format_version,
        flags,
        core,
        extensions,
    })
}

fn read_u32(bytes: &[u8]) -> u32 {
    u32::from_le_bytes([bytes[0], bytes[1], bytes[2], bytes[3]])
}

/// Streaming reader with a hard per-record body limit.
///
/// Only one body is retained at a time. A frame that is too large is skipped
/// using its declared length, and a record-level decode failure consumes that
/// record before returning the error, so a caller may continue with the next
/// record.
pub struct RecordReader<R> {
    inner: R,
    max_record_bytes: usize,
    body: Vec<u8>,
    next_index: u64,
}

impl<R: Read> RecordReader<R> {
    pub fn new(inner: R) -> Self {
        Self::with_limit(inner, DEFAULT_MAX_RECORD_BYTES)
    }

    pub fn with_limit(inner: R, max_record_bytes: usize) -> Self {
        Self {
            inner,
            max_record_bytes,
            body: Vec::new(),
            next_index: 0,
        }
    }

    pub fn max_record_bytes(&self) -> usize {
        self.max_record_bytes
    }

    pub fn next_index(&self) -> u64 {
        self.next_index
    }

    /// Read and decode the next record.
    ///
    /// `Ok(None)` means clean end of input. A returned `Err` has already
    /// consumed the whole framed record when the frame was intact.
    pub fn next_record(
        &mut self,
        registry: &ExtensionRegistry,
    ) -> Result<Option<Record<'_>>, StreamError> {
        let record_index = self.next_index;
        let mut header = [0_u8; HEADER_LEN];
        let header_read = read_full(&mut self.inner, &mut header)?;
        if header_read == 0 {
            return Ok(None);
        }
        if header_read != HEADER_LEN {
            return Err(StreamError::TruncatedHeader {
                record_index,
                read: header_read,
            });
        }

        if header[..MAGIC.len()] != MAGIC {
            return Err(StreamError::Decode {
                record_index,
                source: DecodeError::BadMagic,
            });
        }
        let format_version = u16::from_le_bytes([header[4], header[5]]);
        let flags = u16::from_le_bytes([header[6], header[7]]);
        let body_len = read_u32(&header[8..12]) as usize;
        self.next_index += 1;

        if format_version != FORMAT_VERSION {
            let skipped = skip_full(&mut self.inner, body_len)?;
            if skipped != body_len {
                return Err(StreamError::TruncatedBody {
                    record_index,
                    declared: body_len,
                    read: skipped,
                });
            }
            return Err(StreamError::Decode {
                record_index,
                source: DecodeError::UnsupportedFormatVersion(format_version),
            });
        }

        if body_len > self.max_record_bytes {
            let skipped = skip_full(&mut self.inner, body_len)?;
            if skipped != body_len {
                return Err(StreamError::TruncatedBody {
                    record_index,
                    declared: body_len,
                    read: skipped,
                });
            }
            return Err(StreamError::FrameTooLarge {
                record_index,
                declared: body_len,
                limit: self.max_record_bytes,
            });
        }

        self.body.resize(body_len, 0);
        let body_read = read_full(&mut self.inner, &mut self.body)?;
        if body_read != body_len {
            return Err(StreamError::TruncatedBody {
                record_index,
                declared: body_len,
                read: body_read,
            });
        }

        decode_body(&self.body, format_version, flags, registry)
            .map(Some)
            .map_err(|source| StreamError::Decode {
                record_index,
                source,
            })
    }
}

fn read_full<R: Read>(reader: &mut R, output: &mut [u8]) -> Result<usize, StreamError> {
    let mut offset = 0;
    while offset < output.len() {
        match reader.read(&mut output[offset..]) {
            Ok(0) => break,
            Ok(read) => offset += read,
            Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
            Err(error) => return Err(StreamError::Io(error)),
        }
    }
    Ok(offset)
}

fn skip_full<R: Read>(reader: &mut R, amount: usize) -> Result<usize, StreamError> {
    let mut scratch = [0_u8; 8192];
    let mut skipped = 0;
    while skipped < amount {
        let wanted = (amount - skipped).min(scratch.len());
        match reader.read(&mut scratch[..wanted]) {
            Ok(0) => break,
            Ok(read) => skipped += read,
            Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
            Err(error) => return Err(StreamError::Io(error)),
        }
    }
    Ok(skipped)
}
