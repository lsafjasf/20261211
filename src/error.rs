use core::fmt;

/// Reasons a decode can fail. Budget violations are distinct from
/// structural corruption so callers can tell hostile input from bad input.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DecodeError {
    /// Nesting depth exceeded `Budgets::max_depth`.
    DepthLimit,
    /// Consumed bytes exceeded `Budgets::max_bytes`.
    ByteLimit,
    /// Decoded element count exceeded `Budgets::max_elements`.
    ElementLimit,
    /// A length prefix ran past the end of its enclosing region.
    Truncated,
    /// Unknown tag byte or malformed varint.
    Malformed,
}

impl fmt::Display for DecodeError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let msg = match self {
            Self::DepthLimit => "nesting depth budget exceeded",
            Self::ByteLimit => "byte budget exceeded",
            Self::ElementLimit => "element count budget exceeded",
            Self::Truncated => "length prefix exceeds enclosing region",
            Self::Malformed => "unknown tag or malformed varint",
        };
        f.write_str(msg)
    }
}

impl std::error::Error for DecodeError {}
