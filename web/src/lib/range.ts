// The time ranges a page can show, in minutes. The API allows up to 6 hours.
export const RANGES = [5, 15, 60, 180, 360]
export const DEFAULT_RANGE = 15

// rangeOf reads a range from a URL parameter, if it is one we offer.
export const rangeOf = (v: string | null): number | undefined => RANGES.find((m) => String(m) === v)

export const rangeWords = (m: number) => (m < 60 ? `last ${m} minutes` : m === 60 ? 'last hour' : `last ${m / 60} hours`)
