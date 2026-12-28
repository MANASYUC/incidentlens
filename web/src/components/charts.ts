import { lazy } from 'react'

// The chart library is the biggest part of the dashboard, so it loads after
// the page itself is on screen.
export const TimeChart = lazy(() => import('./TimeChart'))
