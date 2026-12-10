use std::collections::{BTreeMap, BTreeSet};

use crate::error::{Registration, RegistrationConflict};

/// Logical identity of one registered extension schema.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct ExtensionKey {
    pub id: u16,
    pub version: u16,
}

impl ExtensionKey {
    pub const fn new(id: u16, version: u16) -> Self {
        Self { id, version }
    }
}

/// Registry of extension schema versions.
///
/// Each extension ID has one active version. A higher version upgrades the
/// extension. An equal version is a duplicate. A lower version is a rollback.
/// Conflicts never mutate the registry, so classification is deterministic
/// and the active version is stable across repeated attempts.
#[derive(Debug, Clone, Default)]
pub struct ExtensionRegistry {
    active: BTreeMap<u16, u16>,
    known_low: Vec<u64>,
    known_high: BTreeSet<ExtensionKey>,
    known_count: usize,
}

impl ExtensionRegistry {
    pub fn new() -> Self {
        Self::default()
    }

    /// Register an extension schema version.
    ///
    /// Accepted registrations retain older versions in the known set so chains
    /// containing those versions remain decodable after an upgrade.
    pub fn register(
        &mut self,
        id: u16,
        version: u16,
    ) -> Result<Registration, RegistrationConflict> {
        let key = ExtensionKey::new(id, version);
        let previous_version = match self.active.get(&id).copied() {
            None => None,
            Some(active) if version > active => Some(active),
            Some(active) if version == active => {
                return Err(RegistrationConflict::DuplicateRegistration {
                    key,
                    active_version: active,
                });
            }
            Some(active) => {
                return Err(RegistrationConflict::VersionRollback {
                    key,
                    active_version: active,
                });
            }
        };

        if version < 64 {
            if self.known_low.is_empty() {
                self.known_low.resize(1024, 0);
            }
            self.known_low[id as usize] |= 1_u64 << version;
        } else {
            self.known_high.insert(key);
        }
        self.known_count += 1;
        self.active.insert(id, version);
        Ok(Registration {
            key,
            previous_version,
        })
    }

    pub fn register_key(
        &mut self,
        key: ExtensionKey,
    ) -> Result<Registration, RegistrationConflict> {
        self.register(key.id, key.version)
    }

    pub fn is_known(&self, id: u16, version: u16) -> bool {
        if version < 64 {
            let word = self.known_low.get(id as usize).copied().unwrap_or(0);
            word & (1_u64 << version) != 0
        } else {
            self.known_high.contains(&ExtensionKey::new(id, version))
        }
    }

    pub fn is_known_key(&self, key: ExtensionKey) -> bool {
        self.is_known(key.id, key.version)
    }

    pub fn active_version(&self, id: u16) -> Option<u16> {
        self.active.get(&id).copied()
    }

    pub fn known_len(&self) -> usize {
        self.known_count
    }

    pub fn active_len(&self) -> usize {
        self.active.len()
    }

    pub fn known_versions(&self, id: u16) -> impl Iterator<Item = u16> + '_ {
        let low_word = self.known_low.get(id as usize).copied().unwrap_or(0);
        let low = (0_u16..64).filter(move |version| low_word & (1_u64 << version) != 0);
        let high = self
            .known_high
            .range(ExtensionKey::new(id, u16::MIN)..=ExtensionKey::new(id, u16::MAX))
            .map(|key| key.version);
        low.chain(high)
    }
}
