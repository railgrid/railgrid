// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

import { useReactiveTimestampNow } from '../portalkit/timestampClock'

/**
 * Delegate to PortalKit's shared wall clock so Console and AgentKit surfaces
 * share one 1 Hz interval instead of running parallel timers.
 */
export const useReactiveNow = useReactiveTimestampNow
