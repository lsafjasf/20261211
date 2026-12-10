"""后台清扫器：按可延后 30 秒的节奏物理回收墓碑代际。"""

from __future__ import annotations

import threading

from gencache.cache import GenerationCache


class Sweeper:
    """周期性调用 cache.sweep() 的守护线程。

    物理删除是惰性、可延后的：逻辑失效在 invalidate() 返回时即已收敛，
    清扫只负责回收内存，因此 interval 不影响正确性。
    """

    def __init__(self, cache: GenerationCache, interval_sec: float = 10.0) -> None:
        if interval_sec <= 0:
            raise ValueError("interval_sec must be positive")
        self._cache = cache
        self._interval = interval_sec
        self._stop = threading.Event()
        self._thread = threading.Thread(
            target=self._run, name="gencache-sweeper", daemon=True
        )

    def start(self) -> None:
        self._thread.start()

    def stop(self, timeout: float = 5.0) -> None:
        self._stop.set()
        self._thread.join(timeout=timeout)

    def _run(self) -> None:
        while not self._stop.wait(self._interval):
            self._cache.sweep()

    def __enter__(self) -> "Sweeper":
        self.start()
        return self

    def __exit__(self, *exc: object) -> None:
        self.stop()
