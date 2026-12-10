use std::fmt;

use crate::{ExtensionKey, EXTENSION_HEADER_LEN, FORMAT_VERSION, HEADER_LEN, MAGIC};

/// Extension bytes supplied to the encoder.
#[derive(Debug, Clone, Copy)]
pub struct ExtensionInput<'a> {
    pub key: ExtensionKey,
    pub flags: u16,
    pub payload: &'a [u8],
}

impl<'a> ExtensionInput<'a> {
    pub const fn new(id: u16, version: u16, payload: &'a [u8]) -> Self {
        Self {
            key: ExtensionKey::new(id, version),
            flags: 0,
            payload,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum EncodeError {
    BodyTooLarge,
    CoreTooLarge,
    ExtensionTooLarge { index: usize },
    TooManyExtensions,
}

impl fmt::Display for EncodeError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::BodyTooLarge => f.write_str("record body exceeds u32::MAX"),
            Self::CoreTooLarge => f.write_str("core payload exceeds u32::MAX"),
            Self::ExtensionTooLarge { index } => {
                write!(f, "extension {index} payload exceeds u32::MAX")
            }
            Self::TooManyExtensions => f.write_str("extension count exceeds u32::MAX"),
        }
    }
}

impl std::error::Error for EncodeError {}

/// Encode a version-1 record.
pub fn encode_record(
    format_version: u16,
    flags: u16,
    core: &[u8],
    extensions: &[ExtensionInput<'_>],
) -> Result<Vec<u8>, EncodeError> {
    let core_len = u32::try_from(core.len()).map_err(|_| EncodeError::CoreTooLarge)?;
    let extension_count =
        u32::try_from(extensions.len()).map_err(|_| EncodeError::TooManyExtensions)?;

    let mut extension_bytes = 0_usize;
    for (index, extension) in extensions.iter().enumerate() {
        let payload_len = u32::try_from(extension.payload.len())
            .map_err(|_| EncodeError::ExtensionTooLarge { index })?;
        extension_bytes = extension_bytes
            .checked_add(EXTENSION_HEADER_LEN + payload_len as usize)
            .ok_or(EncodeError::BodyTooLarge)?;
    }

    let body_len = 4_usize
        .checked_add(core.len())
        .and_then(|value| value.checked_add(4))
        .and_then(|value| value.checked_add(extension_bytes))
        .ok_or(EncodeError::BodyTooLarge)?;
    let body_len = u32::try_from(body_len).map_err(|_| EncodeError::BodyTooLarge)?;

    let mut output = Vec::with_capacity(HEADER_LEN + body_len as usize);
    output.extend_from_slice(&MAGIC);
    output.extend_from_slice(&format_version.to_le_bytes());
    output.extend_from_slice(&flags.to_le_bytes());
    output.extend_from_slice(&body_len.to_le_bytes());
    output.extend_from_slice(&core_len.to_le_bytes());
    output.extend_from_slice(core);
    output.extend_from_slice(&extension_count.to_le_bytes());
    for extension in extensions {
        output.extend_from_slice(&extension.key.id.to_le_bytes());
        output.extend_from_slice(&extension.key.version.to_le_bytes());
        output.extend_from_slice(&extension.flags.to_le_bytes());
        output.extend_from_slice(&(extension.payload.len() as u32).to_le_bytes());
        output.extend_from_slice(extension.payload);
    }
    Ok(output)
}

/// Encode a version-1 record with zero record and extension flags.
pub fn encode_record_v1(
    core: &[u8],
    extensions: &[ExtensionInput<'_>],
) -> Result<Vec<u8>, EncodeError> {
    encode_record(FORMAT_VERSION, 0, core, extensions)
}
