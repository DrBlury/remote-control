//! Exponential reconnect backoff with symmetric jitter.

use std::time::{Duration, SystemTime, UNIX_EPOCH};

pub struct Policy {
    base: Duration,
    max: Duration,
    jitter: f64,
    rng: XorShift,
}

impl Policy {
    pub fn new(base: Duration, max: Duration, jitter: f64) -> Self {
        let seed = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|d| d.as_nanos() as u64)
            .unwrap_or(1);
        Self::with_seed(base, max, jitter, seed)
    }

    pub fn with_seed(base: Duration, max: Duration, jitter: f64, seed: u64) -> Self {
        let base = if base.is_zero() {
            Duration::from_secs(1)
        } else {
            base
        };
        let max = max.max(base);
        let jitter = if jitter.is_finite() && jitter > 0.0 {
            jitter
        } else {
            0.0
        };
        Self {
            base,
            max,
            jitter,
            rng: XorShift::new(seed),
        }
    }

    /// Delay before reconnect attempt number `attempt` (0-based): the base
    /// doubles per attempt up to the cap, then is spread by +/- jitter.
    pub fn duration(&mut self, attempt: u32) -> Duration {
        let mut delay = self.base;
        for _ in 0..attempt {
            delay = delay.saturating_mul(2);
            if delay >= self.max {
                delay = self.max;
                break;
            }
        }
        if self.jitter == 0.0 {
            return delay;
        }
        let nanos = delay.as_nanos() as f64;
        let window = self.jitter * nanos;
        let jittered = (nanos - window) + self.rng.next_f64() * (2.0 * window);
        Duration::from_nanos(jittered.max(1_000_000.0) as u64)
    }
}

/// xorshift64*: tiny, fast and good enough to de-synchronise reconnects.
struct XorShift(u64);

impl XorShift {
    fn new(seed: u64) -> Self {
        Self(if seed == 0 {
            0x9E37_79B9_7F4A_7C15
        } else {
            seed
        })
    }

    fn next_f64(&mut self) -> f64 {
        let mut x = self.0;
        x ^= x >> 12;
        x ^= x << 25;
        x ^= x >> 27;
        self.0 = x;
        let value = x.wrapping_mul(0x2545_F491_4F6C_DD1D);
        (value >> 11) as f64 / (1u64 << 53) as f64
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn grows_exponentially_and_caps() {
        let mut policy = Policy::with_seed(
            Duration::from_millis(100),
            Duration::from_millis(800),
            0.0,
            7,
        );
        let got: Vec<u128> = (0..6).map(|a| policy.duration(a).as_millis()).collect();
        assert_eq!(got, vec![100, 200, 400, 800, 800, 800]);
    }

    #[test]
    fn jitter_stays_in_range() {
        let mut policy =
            Policy::with_seed(Duration::from_secs(1), Duration::from_secs(10), 0.25, 42);
        let mut distinct = std::collections::HashSet::new();
        for _ in 0..500 {
            let d = policy.duration(0);
            assert!(
                d >= Duration::from_millis(750) && d <= Duration::from_millis(1250),
                "{d:?} out of range"
            );
            distinct.insert(d);
        }
        assert!(distinct.len() > 100, "jitter should vary");
    }

    #[test]
    fn sanitises_inputs() {
        let mut policy = Policy::with_seed(Duration::ZERO, Duration::ZERO, -1.0, 1);
        assert_eq!(policy.duration(0), Duration::from_secs(1));
        assert_eq!(policy.duration(5), Duration::from_secs(1));
    }
}
