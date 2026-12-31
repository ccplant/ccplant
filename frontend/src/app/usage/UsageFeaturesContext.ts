'use client'

import { createContext } from 'react'
import type { UsageFeatures } from '@/types/user'

// Older servers omit usage from /user/info and support the original UI.
export const legacyUsage: UsageFeatures = { model: true, runtime: true }
export const UsageFeaturesContext = createContext(legacyUsage)
