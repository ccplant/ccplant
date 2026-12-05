'use client'

import { ScopeGate } from '../../sections/ScopeGate'
import { HomeChannelSection } from '../../sections/HomeChannelSection'

export default function Page() {
  return <ScopeGate><HomeChannelSection /></ScopeGate>
}
