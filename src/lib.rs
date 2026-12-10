//! Version-aware framing for records with independently versioned extensions.
//!
//! The wire format and conflict rules are specified in `docs/FORMAT.md`.

mod encode;
mod error;
mod format;
mod registry;

pub use encode::{encode_record, encode_record_v1, EncodeError, ExtensionInput};
pub use error::{DecodeError, Registration, RegistrationConflict, RegistryError, StreamError};
pub use format::{
    decode_record, decode_record_with_limit, Extension, ExtensionState, Record, RecordReader,
    DEFAULT_MAX_RECORD_BYTES, EXTENSION_HEADER_LEN, FORMAT_VERSION, HEADER_LEN, MAGIC,
};
pub use registry::{ExtensionKey, ExtensionRegistry};
