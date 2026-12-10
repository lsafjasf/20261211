/// A decoded item.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Value {
    Int(u64),
    Bytes(Vec<u8>),
    Message(Vec<Value>),
}

impl Value {
    /// Total number of items in the tree, including this one.
    pub fn element_count(&self) -> u64 {
        match self {
            Value::Int(_) | Value::Bytes(_) => 1,
            Value::Message(items) => {
                1 + items.iter().map(Value::element_count).sum::<u64>()
            }
        }
    }

    /// Maximum nesting depth of the tree (a leaf is depth 1).
    pub fn depth(&self) -> u32 {
        match self {
            Value::Int(_) | Value::Bytes(_) => 1,
            Value::Message(items) => {
                1 + items.iter().map(Value::depth).max().unwrap_or(0)
            }
        }
    }
}
