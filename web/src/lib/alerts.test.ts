import { describe, expect, it } from 'vitest'
import type { Alert } from '../api/types'
import { placeName, status, undelivered } from './alerts'

const alert = (over: Partial<Alert>): Alert => ({
  alert_id: 1, kind: 'opened', incident_id: 7, state: 'sent', attempts: 1, error: null, created_at: '2026-12-28T12:00:00Z',
  sent_at: '2026-12-28T12:00:02Z', target: { kind: 'slack', host: 'hooks.slack.com' }, ...over,
})

describe('alerts', () => {
  it('names a place the way people do', () => {
    expect(placeName({ kind: 'slack', host: 'hooks.slack.com' })).toBe('Slack')
    expect(placeName({ kind: 'discord', host: 'discord.com' })).toBe('Discord')
    expect(placeName({ kind: 'webhook', host: 'ops.example.com' })).toBe('ops.example.com')
  })
  it('says what became of an alert', () => {
    expect(status(alert({}))).toMatchObject({ tone: 'good', text: expect.stringMatching(/^Told Slack that it opened, /) })
    expect(status(alert({ kind: 'closed' })).text).toMatch(/^Told Slack that it was closed, /)
    expect(status(alert({ state: 'pending', sent_at: null, attempts: 0 }))).toMatchObject({ tone: 'muted', text: 'Telling Slack that it opened' })
    expect(status(alert({ state: 'pending', sent_at: null, attempts: 2, error: 'it answered HTTP 500' }))).toMatchObject({ tone: 'warn', text: 'Could not tell Slack that it opened yet: it answered HTTP 500. Trying again' })
    expect(status(alert({ state: 'failed', sent_at: null, attempts: 8, error: 'it answered HTTP 404' }))).toMatchObject({ tone: 'bad', text: 'Could not tell Slack that it opened: it answered HTTP 404' })
  })
  it('stops warning about a place once something arrived there again', () => {
    const failed = alert({ alert_id: 2, state: 'failed', error: 'it answered HTTP 404' })
    expect(undelivered([failed, alert({ alert_id: 1 })])).toEqual([failed])
    expect(undelivered([alert({ alert_id: 3, kind: 'test' }), failed])).toEqual([])
  })
})
