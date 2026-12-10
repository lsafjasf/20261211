"""Pressure levels and request priority classes."""

from __future__ import annotations

import enum


class Level(enum.IntEnum):
    """Memory pressure tiers, ordered from healthiest to most severe."""

    NORMAL = 0
    ELEVATED = 1
    HIGH = 2
    CRITICAL = 3


class Priority(enum.IntEnum):
    """Traffic classes; lower integer value means more important."""

    CRITICAL = 0
    HIGH = 1
    NORMAL = 2
    LOW = 3


DEFAULT_ENTER_THRESHOLDS = (
    0.70,  # Level.ELEVATED enters at 70% of the RSS limit
    0.82,  # Level.HIGH
    0.90,  # Level.CRITICAL
)

DEFAULT_EXIT_MARGIN = 0.05
DEFAULT_CONFIRM_TICKS = 2
