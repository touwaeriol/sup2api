//! Per-account in-memory store of invalidated encrypted-content SHA-256 digests
//! backed by `mini_moka` (design §6).

use std::collections::{HashSet, VecDeque};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use mini_moka::sync::{Cache, ConcurrentCacheExt};

pub(crate) const MAX_TRACKED_ACCOUNTS: u64 = 1024;
pub(crate) const MAX_DIGESTS_PER_ACCOUNT: usize = 512;
pub(crate) const ACCOUNT_MEMORY_TTL: Duration = Duration::from_secs(60 * 60);

#[derive(Default)]
struct AccountDigestSet {
    order: VecDeque<(String, Instant)>,
    set: HashSet<String>,
}

impl AccountDigestSet {
    fn prune_expired(&mut self, now: Instant, ttl: Duration) {
        while let Some((_, inserted_at)) = self.order.front() {
            if now.saturating_duration_since(*inserted_at) >= ttl {
                if let Some((expired, _)) = self.order.pop_front() {
                    self.set.remove(&expired);
                }
            } else {
                break;
            }
        }
    }

    fn insert(&mut self, digest: String, now: Instant, max_entries: usize) {
        if digest.is_empty() || max_entries == 0 {
            return;
        }
        if self.set.contains(&digest) {
            self.order.retain(|(d, _)| d != &digest);
            self.order.push_back((digest, now));
            return;
        }
        while self.order.len() >= max_entries {
            if let Some((evicted, _)) = self.order.pop_front() {
                self.set.remove(&evicted);
            }
        }
        self.set.insert(digest.clone());
        self.order.push_back((digest, now));
    }
}

/// Thread-safe per-account memory of known-bad ciphertext digests.
pub(crate) struct RectifyMemory {
    accounts: Cache<i64, Arc<Mutex<AccountDigestSet>>>,
    insert_lock: Mutex<()>,
    max_per_account: usize,
    ttl: Duration,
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

    pub(crate) fn with_limits(max_accounts: u64, max_per_account: usize, ttl: Duration) -> Self {
        Self {
            accounts: Cache::builder()
                .max_capacity(max_accounts)
                .time_to_idle(ttl)
                .build(),
            insert_lock: Mutex::new(()),
            max_per_account,
            ttl,
        }
    }

    /// Returns a snapshot of non-expired digests recorded for `account_id`,
    /// or `None` when `account_id <= 0` or the account has no active entries.
    pub(crate) fn get_digests(&self, account_id: i64) -> Option<HashSet<String>> {
        if account_id <= 0 {
            return None;
        }
        let slot = self.accounts.get(&account_id)?;
        let snapshot = {
            let Ok(mut guard) = slot.lock() else {
                return None;
            };
            guard.prune_expired(Instant::now(), self.ttl);
            if guard.set.is_empty() {
                None
            } else {
                Some(guard.set.clone())
            }
        };
        if snapshot.is_none() {
            self.accounts.invalidate(&account_id);
        }
        snapshot
    }

    /// Records invalidated ciphertext digests for `account_id` after a rectified
    /// retry succeeds with 2xx. Ignores `account_id <= 0` and empty slices.
    pub(crate) fn record_digests(&self, account_id: i64, digests: &[String]) {
        if account_id <= 0 || self.max_per_account == 0 || !digests.iter().any(|d| !d.is_empty()) {
            return;
        }
        let slot = match self.accounts.get(&account_id) {
            Some(existing) => existing,
            None => {
                let Ok(_guard) = self.insert_lock.lock() else {
                    return;
                };
                match self.accounts.get(&account_id) {
                    Some(existing) => existing,
                    None => {
                        let created = Arc::new(Mutex::new(AccountDigestSet::default()));
                        self.accounts.insert(account_id, created.clone());
                        self.accounts.sync();
                        created
                    }
                }
            }
        };

        let now = Instant::now();
        let Ok(mut guard) = slot.lock() else {
            return;
        };
        guard.prune_expired(now, self.ttl);
        for digest in digests {
            guard.insert(digest.clone(), now, self.max_per_account);
        }
    }

    #[cfg(test)]
    pub(crate) fn tracked_account_count(&self) -> u64 {
        self.accounts.sync();
        self.accounts.entry_count()
    }
}
