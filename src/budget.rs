/// Three independent resource budgets for one decode operation.
///
/// Each budget is enforced separately; exceeding any single one aborts the
/// decode immediately, regardless of the remaining headroom in the others.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Budgets {
    /// Maximum nesting depth. A top-level item is depth 1.
    pub max_depth: u32,
    /// Maximum input bytes the decode may consume.
    pub max_bytes: u64,
    /// Maximum number of items (scalars, byte strings, messages) decoded.
    pub max_elements: u64,
}

impl Budgets {
    pub const fn new(max_depth: u32, max_bytes: u64, max_elements: u64) -> Self {
        Self {
            max_depth,
            max_bytes,
            max_elements,
        }
    }

    /// Effectively unlimited budgets (bounded only by `u64`/`u32` range).
    pub const fn unlimited() -> Self {
        Self::new(u32::MAX, u64::MAX, u64::MAX)
    }
}

impl Default for Budgets {
    /// Conservative defaults: 128 levels, 16 MiB, 1M elements.
    fn default() -> Self {
        Self::new(128, 16 * 1024 * 1024, 1_000_000)
    }
}

/// Mutable counters for a single in-progress decode. Purely local to the
/// decoding thread: no atomics, no shared state, so concurrent decoders
/// never contend on budget bookkeeping.
#[derive(Debug, Clone, Copy)]
pub(crate) struct Spend {
    pub bytes: u64,
    pub elements: u64,
}

impl Spend {
    pub(crate) fn new() -> Self {
        Self {
            bytes: 0,
            elements: 0,
        }
    }
}
