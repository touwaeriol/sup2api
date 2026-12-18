//! Counters of the shared state calls (`serve`): how long the statesvc calls
//! take and how often a compare-and-swap conflicts. Every [`REPORT_EVERY`]
//! with calls in it, one line goes to stderr; it starts `warning:` (after the
//! helper's name, like every helper warning) when a call was slow or the
//! swaps were contended, so the core logs it as a warning.

use std::sync::atomic::{AtomicU64, Ordering::Relaxed};
use std::time::{Duration, Instant};

/// How often the counters are reported (and reset).
pub const REPORT_EVERY: Duration = Duration::from_secs(300);
/// A state call taking this long counts as slow.
const SLOW_CALL: Duration = Duration::from_secs(1);
/// Swaps are contended when at least this share of them conflicted...
const CONTENDED_SHARE: u64 = 4;
/// ...and at least this many did.
const CONTENDED_MIN: u64 = 20;

#[derive(Default)]
pub struct StateStats {
    calls: AtomicU64,
    failed: AtomicU64,
    total_us: AtomicU64,
    max_us: AtomicU64,
    slow: AtomicU64,
    swaps: AtomicU64,
    conflicts: AtomicU64,
    replays: AtomicU64,
}

/// The process-wide counters.
pub static STATS: StateStats = StateStats {
    calls: AtomicU64::new(0),
    failed: AtomicU64::new(0),
    total_us: AtomicU64::new(0),
    max_us: AtomicU64::new(0),
    slow: AtomicU64::new(0),
    swaps: AtomicU64::new(0),
    conflicts: AtomicU64::new(0),
    replays: AtomicU64::new(0),
};

/// One reporting period's counts.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Snapshot {
    pub calls: u64,
    pub failed: u64,
    pub total_us: u64,
    pub max_us: u64,
    pub slow: u64,
    pub swaps: u64,
    pub conflicts: u64,
    pub replays: u64,
}

/// How a compare-and-swap of a read-modify-write came out.
pub enum Swap {
    Landed,
    /// Another writer won: `f` reruns.
    Conflict,
    /// The answer was a conflict with our own value (a replay): landed.
    Replayed,
    /// A delete found the key already gone: done, but whose delete (or
    /// expiry) it was cannot be told, so it counts as neither a replay nor
    /// a conflict (only in `swaps`).
    Gone,
}

impl Swap {
    /// How a swap that wrote `wrote` (None: a delete) came out, the key now
    /// holding `current`.
    pub fn of(swapped: bool, wrote: Option<&[u8]>, current: Option<&[u8]>) -> Self {
        match (swapped, wrote, current) {
            (true, _, _) => Swap::Landed,
            (false, None, None) => Swap::Gone,
            (false, w, c) if w == c => Swap::Replayed,
            _ => Swap::Conflict,
        }
    }
}

impl StateStats {
    /// One statesvc call that took `took` (cancelled calls included).
    pub fn call(&self, took: Duration, failed: bool) {
        let us = took.as_micros().min(u128::from(u64::MAX)) as u64;
        self.calls.fetch_add(1, Relaxed);
        self.total_us.fetch_add(us, Relaxed);
        self.max_us.fetch_max(us, Relaxed);
        if failed {
            self.failed.fetch_add(1, Relaxed);
        }
        if took >= SLOW_CALL {
            self.slow.fetch_add(1, Relaxed);
        }
    }

    pub fn swap(&self, outcome: Swap) {
        self.swaps.fetch_add(1, Relaxed);
        match outcome {
            Swap::Landed | Swap::Gone => {}
            Swap::Conflict => {
                self.conflicts.fetch_add(1, Relaxed);
            }
            Swap::Replayed => {
                self.replays.fetch_add(1, Relaxed);
            }
        }
    }

    /// The counts so far (tests: other tests add to them too).
    #[cfg(test)]
    pub fn peek(&self) -> Snapshot {
        Snapshot {
            calls: self.calls.load(Relaxed),
            failed: self.failed.load(Relaxed),
            total_us: self.total_us.load(Relaxed),
            max_us: self.max_us.load(Relaxed),
            slow: self.slow.load(Relaxed),
            swaps: self.swaps.load(Relaxed),
            conflicts: self.conflicts.load(Relaxed),
            replays: self.replays.load(Relaxed),
        }
    }

    /// Takes the counts so far and starts a new period.
    pub fn take(&self) -> Snapshot {
        Snapshot {
            calls: self.calls.swap(0, Relaxed),
            failed: self.failed.swap(0, Relaxed),
            total_us: self.total_us.swap(0, Relaxed),
            max_us: self.max_us.swap(0, Relaxed),
            slow: self.slow.swap(0, Relaxed),
            swaps: self.swaps.swap(0, Relaxed),
            conflicts: self.conflicts.swap(0, Relaxed),
            replays: self.replays.swap(0, Relaxed),
        }
    }
}

impl Snapshot {
    fn contended(&self) -> bool {
        self.conflicts >= CONTENDED_MIN && self.conflicts * CONTENDED_SHARE >= self.swaps
    }

    /// The report line of the period (None: nothing happened).
    pub fn line(&self, period: Duration) -> Option<String> {
        if self.calls == 0 && self.swaps == 0 {
            return None;
        }
        let avg_ms = self.total_us / self.calls.max(1) / 1000;
        let counts = format!(
            "period_s={} calls={} failed={} avg_ms={avg_ms} max_ms={} slow={} swaps={} conflicts={} replays={}",
            period.as_secs(),
            self.calls,
            self.failed,
            self.max_us / 1000,
            self.slow,
            self.swaps,
            self.conflicts,
            self.replays,
        );
        Some(if self.slow > 0 || self.contended() {
            format!("sub2api-codex-cli: warning: shared state slow or contended: {counts}")
        } else {
            format!("sub2api-codex-cli: shared state stats: {counts}")
        })
    }
}

/// Times one statesvc call: recorded when dropped, so a call whose request
/// went away (not a failure) still counts.
pub struct CallTimer {
    started: Instant,
    failed: bool,
}

impl CallTimer {
    pub fn start() -> Self {
        Self {
            started: Instant::now(),
            failed: false,
        }
    }

    pub fn failed(&mut self) {
        self.failed = true;
    }
}

impl Drop for CallTimer {
    fn drop(&mut self) {
        STATS.call(self.started.elapsed(), self.failed);
    }
}

/// Reports the counters every [`REPORT_EVERY`] for as long as the runtime
/// runs (`serve`).
pub fn spawn_reporter() {
    tokio::spawn(async {
        let mut every = tokio::time::interval(REPORT_EVERY);
        every.tick().await;
        loop {
            every.tick().await;
            if let Some(line) = STATS.take().line(REPORT_EVERY) {
                eprintln!("{line}");
            }
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn swap_outcomes_are_classified() {
        assert!(matches!(
            Swap::of(true, Some(b"a"), Some(b"a")),
            Swap::Landed
        ));
        assert!(matches!(
            Swap::of(false, Some(b"a"), Some(b"a")),
            Swap::Replayed
        ));
        assert!(matches!(
            Swap::of(false, Some(b"a"), Some(b"b")),
            Swap::Conflict
        ));
        // A delete finding the key already gone may be anyone's delete (or
        // its expiry): not counted as a replay of ours.
        assert!(matches!(Swap::of(false, None, None), Swap::Gone));
    }

    #[test]
    fn a_period_reports_its_counts_and_warns_when_slow_or_contended() {
        let st = StateStats::default();
        assert_eq!(
            st.take().line(REPORT_EVERY),
            None,
            "a quiet period says nothing"
        );

        st.call(Duration::from_millis(4), false);
        st.call(Duration::from_millis(8), true);
        st.swap(Swap::Landed);
        st.swap(Swap::Conflict);
        st.swap(Swap::Replayed);
        let line = st.take().line(REPORT_EVERY).unwrap();
        assert_eq!(
            line,
            "sub2api-codex-cli: shared state stats: period_s=300 calls=2 failed=1 avg_ms=6 max_ms=8 slow=0 swaps=3 conflicts=1 replays=1"
        );
        assert_eq!(st.take(), Snapshot::default(), "taking resets");

        st.call(SLOW_CALL, false);
        let line = st.take().line(REPORT_EVERY).unwrap();
        assert!(
            line.starts_with("sub2api-codex-cli: warning: shared state slow"),
            "{line}"
        );

        for _ in 0..CONTENDED_MIN {
            st.swap(Swap::Conflict);
            st.swap(Swap::Landed);
        }
        let line = st.take().line(REPORT_EVERY).unwrap();
        assert!(
            line.contains("warning:") && line.contains("conflicts=20"),
            "{line}"
        );
        // A few conflicts among many swaps are normal.
        for _ in 0..CONTENDED_MIN {
            st.swap(Swap::Conflict);
        }
        for _ in 0..(CONTENDED_MIN * CONTENDED_SHARE) {
            st.swap(Swap::Landed);
        }
        assert!(!st.take().line(REPORT_EVERY).unwrap().contains("warning:"));
    }
}
