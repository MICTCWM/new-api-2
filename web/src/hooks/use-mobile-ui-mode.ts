/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useCallback, useEffect, useState } from 'react'

export type MobileUiMode = 'comfort' | 'classic'

const STORAGE_KEY = 'mobile_ui_modes'

function readMobileUiMode(pageKey: string): MobileUiMode {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return 'comfort'
    const modes = JSON.parse(raw) as Record<string, unknown>
    return modes[pageKey] === 'classic' ? 'classic' : 'comfort'
  } catch {
    return 'comfort'
  }
}

function writeMobileUiMode(pageKey: string, mode: MobileUiMode) {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    const modes = raw ? (JSON.parse(raw) as Record<string, unknown>) : {}
    modes[pageKey] = mode
    localStorage.setItem(STORAGE_KEY, JSON.stringify(modes))
  } catch {
    /* Private mode or disabled storage: keep the in-memory choice. */
  }
}

/**
 * Per-page mobile density choice. The comfortable layout is the default; the
 * classic choice keeps the original mobile layout reachable from the same
 * screen instead of trapping users in the new presentation.
 */
export function useMobileUiMode(
  pageKey: string
): [MobileUiMode, (mode: MobileUiMode) => void] {
  const [mode, setModeState] = useState<MobileUiMode>(() =>
    readMobileUiMode(pageKey)
  )

  const setMode = useCallback(
    (next: MobileUiMode) => {
      setModeState(next)
      writeMobileUiMode(pageKey, next)
    },
    [pageKey]
  )

  // Re-read when switching between usage-log sections: the page key changes
  // while this component stays mounted, so state cannot rely on first mount.
  useEffect(() => {
    setModeState(readMobileUiMode(pageKey))
  }, [pageKey])

  useEffect(() => {
    const handleStorage = (event: StorageEvent) => {
      if (event.key !== STORAGE_KEY) return
      setModeState(readMobileUiMode(pageKey))
    }
    window.addEventListener('storage', handleStorage)
    return () => window.removeEventListener('storage', handleStorage)
  }, [pageKey])

  return [mode, setMode]
}
