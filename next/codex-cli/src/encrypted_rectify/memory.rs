//! Per-account in-memory store of invalidated encrypted-content SHA-256 digests
//! backed by `mini_moka` (design §6).

use std::collections::HashSet;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use mini_moka::sync::{Cache, ConcurrentCacheExt};

pub(super) const MAX_TRACKED_ACCOUNTS: u64 = 256;
pub(super) const MAX_DIGESTS_PER_ACCOUNT: usize = 2048;
const ACCOUNT_MEMORY_TTL: Duration = Duration::from_secs(60 * 60);

/// Thread-safe per-account memory of known-bad ciphertext digests.
pub(crate) struct RectifyMemory {
    accounts: Cache<i64, Arc<HashSet<String>>>,
    write_lock: Mutex<()>,
    max_per_account: usize,
}

impl Default for RectifyMemory {
    fn default() -> Self {
        Self::new()
    }
}

impl RectifyMemory {
    pub(crate) fn new() -> Self {
        Self::with_limits(
            MAX_TRACKED_ACCOUNTS,
            MAX_DIGESTS_PER_ACCOUNT,
            ACCOUNT_MEMORY_TTL,
        )
    }

    pub(super) fn with_limits(max_accounts: u64, max_per_account: usize, ttl: Duration) -> Self {
        Self {
            accounts: Cache::builder()
                .max_capacity(max_accounts)
                .time_to_live(ttl)
                .build(),
            write_lock: Mutex::new(()),
            max_per_account,
        }
    }

    /// Returns a zero-copy `Arc` snapshot of non-expired digests recorded for
    /// `account_id`, or `None` when `account_id <= 0` or no entry is present.
    pub(super) fn get_digests(&self, account_id: i64) -> Option<Arc<HashSet<String>>> {
        if account_id <= 0 {
            return None;
        }
        self.accounts.get(&account_id)
    }

    /// Records invalidated ciphertext digests for `account_id` after a rectified
    /// retry succeeds with 2xx. Ignores `account_id <= 0` and empty slices.
    pub(super) fn record_digests(&self, account_id: i64, digests: &[String]) {
        if account_id <= 0 || self.max_per_account == 0 || !digests.iter().any(|d| !d.is_empty()) {
            return;
        }
        let Ok(_guard) = self.write_lock.lock() else {
            return;
        };
        let existing = self.accounts.get(&account_id);
        let cap = existing
            .as_ref()
            .map_or(0, |s| s.len())
            .saturating_add(digests.len())
            .min(self.max_per_account);
        let mut next = HashSet::with_capacity(cap);

        for digest in digests.iter().rev() {
            if !digest.is_empty() && next.len() < self.max_per_account {
                next.insert(digest.clone());
            }
        }
        if let Some(prev) = existing.as_deref() {
            for digest in prev {
                if next.len() >= self.max_per_account {
                    break;
                }
                next.insert(digest.clone());
            }
        }

        if !next.is_empty() {
            self.accounts.insert(account_id, Arc::new(next));
            self.accounts.sync();
        }
    }

    #[cfg(test)]
    pub(super) fn tracked_account_count(&self) -> u64 {
        self.accounts.sync();
        self.accounts.entry_count()
    }
}
