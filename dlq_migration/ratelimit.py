"""令牌桶限速器：迁移流量限速，且消费者容量不得低于基线的 50%。"""

from __future__ import annotations

import threading
import time

MIN_CONSUMER_FACTOR = 0.5  # 消费者限速下限：不得压到 50% 以下


class TokenBucket:
    """平滑令牌桶：rate 为每秒放行条数。"""

    def __init__(self, rate: float, burst: int):
        if rate <= 0:
            raise ValueError("rate must be positive")
        self.rate = float(rate)
        self.capacity = max(1, burst)
        self._tokens = float(self.capacity)
        self._last = time.monotonic()
        self._lock = threading.Lock()

    def acquire(self, n: int = 1) -> None:
        """阻塞直到可取走 n 个令牌。允许 n 超过桶容量（透支后按速率等待）。"""
        with self._lock:
            now = time.monotonic()
            self._tokens = min(self.capacity,
                               self._tokens + (now - self._last) * self.rate)
            self._last = now
            self._tokens -= n
            if self._tokens >= 0:
                return
            wait = -self._tokens / self.rate
        time.sleep(wait)


class ConsumerThrottle:
    """消费者限速控制器：factor 钳制在 [0.5, 1.0]，保证至少一半容量。"""

    def __init__(self, baseline_rate: float):
        if baseline_rate <= 0:
            raise ValueError("baseline_rate must be positive")
        self.baseline_rate = float(baseline_rate)
        self._factor = 1.0

    @property
    def factor(self) -> float:
        return self._factor

    @property
    def effective_rate(self) -> float:
        return self.baseline_rate * self._factor

    def set_factor(self, factor: float) -> float:
        """设置限速比例；低于 50% 的请求会被钳制到 50%。返回实际生效值。"""
        self._factor = min(1.0, max(MIN_CONSUMER_FACTOR, factor))
        return self._factor
