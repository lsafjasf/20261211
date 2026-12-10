 //! Nested message decoder with three independent resource budgets:
 //! nesting depth, consumed bytes, and decoded element count.
 //!
 //! Wire format: a message is a sequence of items. Each item starts with a
 //! 1-byte tag:
 //!   0x00  varint scalar (LEB128 u64 follows)
 //!   0x01  byte string   (varint length L, then L raw bytes)
 //!   0x02  nested message(varint length L, then L bytes of nested items)
 //! A stream ends at the end of its enclosing length-delimited region.

 mod budget;
 mod decoder;
 mod error;
 mod value;

 pub use budget::Budgets;
 pub use decoder::{decode, decode_unchecked, encode};
 pub use error::DecodeError;
 pub use value::Value;
