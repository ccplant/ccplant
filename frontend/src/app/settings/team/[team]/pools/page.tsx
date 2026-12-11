'use client'

import { ScopeGate } from '../../../sections/ScopeGate'
import { PoolsSection } from '../../../sections/PoolsSection'

export default function Page() {
  return <ScopeGate><PoolsSection /></ScopeGate>
}
