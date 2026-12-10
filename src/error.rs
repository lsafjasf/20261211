use std::fmt;
use std::io;

use crate::registry::ExtensionKey;

/// Failure while decoding one framed record.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum DecodeError {
    BadMagic,
    UnsupportedFormatVersion(u16),
    Truncated {
        needed: usize,
        available: usize,
    },
    RecordTooLarge {
        declared: usize,
        limit: usize,
    },
    CoreLengthOutOfBounds {
        declared: usize,
        body_len: usize,
    },
    TruncatedCore {
        declared: usize,
        available: usize,
    },
    ExtensionCountOutOfBounds {
        declared: u32,
        body_len: usize,
    },
    TruncatedExtensionHeader {
        index: usize,
        needed: usize,
        available: usize,
    },
    ExtensionLengthOutOfBounds {
        index: usize,
        declared: usize,
        available: usize,
    },
    TrailingBodyBytes {
        remaining: usize,
    },
}

impl fmt::Display for DecodeError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::BadMagic => f.write_str("invalid record magic"),
            Self::UnsupportedFormatVersion(v) => {
                write!(f, "unsupported record format version {v}")
            }
            Self::Truncated { needed, available } => {
                write!(f, "truncated record: need {needed} bytes, have {available}")
            }
            Self::RecordTooLarge { declared, limit } => {
                write!(f, "record body is {declared} bytes; limit is {limit}")
            }
            Self::CoreLengthOutOfBounds { declared, body_len } => {
                write!(f, "core length {declared} exceeds body length {body_len}")
            }
            Self::TruncatedCore {
                declared,
                available,
            } => write!(
                f,
                "truncated core: declared {declared} bytes, have {available}"
            ),
            Self::ExtensionCountOutOfBounds { declared, body_len } => write!(
                f,
                "extension count {declared} cannot fit in body of {body_len} bytes"
            ),
            Self::TruncatedExtensionHeader {
                index,
                needed,
                available,
            } => write!(
                f,
                "extension {index} header needs {needed} bytes, have {available}"
            ),
            Self::ExtensionLengthOutOfBounds {
                index,
                declared,
                available,
            } => write!(
                f,
                "extension {index} declares {declared} payload bytes, have {available}"
            ),
            Self::TrailingBodyBytes { remaining } => {
                write!(f, "record body has {remaining} trailing bytes")
            }
        }
    }
}

impl std::error::Error for DecodeError {}

/// Failure from the bounded streaming reader.
#[derive(Debug)]
pub enum StreamError {
    Io(io::Error),
    TruncatedHeader {
        record_index: u64,
        read: usize,
    },
    TruncatedBody {
        record_index: u64,
        declared: usize,
        read: usize,
    },
    FrameTooLarge {
        record_index: u64,
        declared: usize,
        limit: usize,
    },
    Decode {
        record_index: u64,
        source: DecodeError,
    },
}

impl StreamError {
    pub fn record_index(&self) -> Option<u64> {
        match self {
            Self::Io(_) => None,
            Self::TruncatedHeader { record_index, .. }
            | Self::TruncatedBody { record_index, .. }
            | Self::FrameTooLarge { record_index, .. }
            | Self::Decode { record_index, .. } => Some(*record_index),
        }
    }
}

impl fmt::Display for StreamError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Io(err) => write!(f, "I/O error: {err}"),
            Self::TruncatedHeader { record_index, read } => write!(
                f,
                "record {record_index} has a truncated header ({read} bytes read)"
            ),
            Self::TruncatedBody {
                record_index,
                declared,
                read,
            } => write!(
                f,
                "record {record_index} declares {declared} body bytes, read {read}"
            ),
            Self::FrameTooLarge {
                record_index,
                declared,
                limit,
            } => write!(
                f,
                "record {record_index} declares {declared} body bytes; limit is {limit}"
            ),
            Self::Decode {
                record_index,
                source,
            } => write!(f, "record {record_index}: {source}"),
        }
    }
}

impl std::error::Error for StreamError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Io(err) => Some(err),
            Self::Decode { source, .. } => Some(source),
            _ => None,
        }
    }
}

impl From<io::Error> for StreamError {
    fn from(value: io::Error) -> Self {
        Self::Io(value)
    }
}

/// Successful registration metadata.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Registration {
    pub key: ExtensionKey,
    pub previous_version: Option<u16>,
}

/// Stable, exhaustive registration failure categories.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RegistrationConflict {
    DuplicateRegistration {
        key: ExtensionKey,
        active_version: u16,
    },
    VersionRollback {
        key: ExtensionKey,
        active_version: u16,
    },
}

impl RegistrationConflict {
    pub fn key(&self) -> ExtensionKey {
        match self {
            Self::DuplicateRegistration { key, .. } | Self::VersionRollback { key, .. } => *key,
        }
    }
}

impl fmt::Display for RegistrationConflict {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::DuplicateRegistration { key, .. } => write!(
                f,
                "duplicate registration for extension {} v{}",
                key.id, key.version
            ),
            Self::VersionRollback { key, .. } => write!(
                f,
                "version rollback for extension {}: attempted v{}",
                key.id, key.version
            ),
        }
    }
}

impl std::error::Error for RegistrationConflict {}

// Kept as an alias for callers that prefer the narrower name.
pub type RegistryError = RegistrationConflict;
