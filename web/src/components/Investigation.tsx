import { useState } from 'react'
import { ApiError, apiGet, apiSend } from '../api/client'
import type { Evidence, Investigation as Inv, InvestigationsResponse, Problem, Report, ReportResponse } from '../api/types'
import { usePoll } from '../api/usePoll'
import { count, ms, time, when } from '../format'
import { cite } from '../lib/report'
import { ErrorItem } from './Errors'
import { AdminPrompt } from './SignIn'

// Investigation shows two reports on the same evidence: one computed by
// rules, one written by Claude. Every claim links to the records behind it.
export function Investigation({ id, active }: { id: number; active: boolean }) {
  const [tab, setTab] = useState<'rules' | 'ai'>('rules')
  return (
    <section className="panel investigation" aria-label="Investigation">
      <div className="investigation-head">
        <h2>Investigation</h2>
        <div className="tabs" role="tablist" aria-label="Report source">
          <button role="tab" aria-selected={tab === 'rules'} className={tab === 'rules' ? 'active' : ''} onClick={() => setTab('rules')}>
            Evidence only
          </button>
          <button role="tab" aria-selected={tab === 'ai'} className={tab === 'ai' ? 'active' : ''} onClick={() => setTab('ai')}>
            AI (Claude)
          </button>
        </div>
      </div>
      {tab === 'rules' ? <RulesReport id={id} active={active} /> : <AIReport id={id} />}
    </section>
  )
}

function RulesReport({ id, active }: { id: number; active: boolean }) {
  // Recomputed by the API on each request; refresh slowly while the
  // incident is still collecting telemetry, once when it is resolved.
  const rep = usePoll((signal) => apiGet<ReportResponse>(`/v1/incidents/${id}/report`, undefined, signal), [id], active ? 15000 : 0)
  if (rep.data === undefined) {
    return <p className="muted">{rep.error ? `Could not load the report: ${rep.error.message}` : 'Reading the evidence…'}</p>
  }
  const { report, evidence: ev, problems } = rep.data
  return (
    <>
      <ReportView r={report} ev={ev} problems={problems} />
      <Basis ev={ev} savedAt={rep.data.saved_at} />
    </>
  )
}

function AIReport({ id }: { id: number }) {
  const list = usePoll((signal) => apiGet<InvestigationsResponse>(`/v1/incidents/${id}/investigations`, undefined, signal), [id], 3000)
  const latest = list.data?.investigations[0]
  const done = latest && (latest.state === 'succeeded' || latest.state === 'failed')
  // The finished investigation, with the exact evidence the model saw.
  const detail = usePoll(
    (signal) => (done ? apiGet<Inv>(`/v1/investigations/${latest.investigation_id}`, undefined, signal) : Promise.resolve(undefined)),
    [done ? latest.investigation_id : 0],
    0,
  )
  const [starting, setStarting] = useState(false)
  const [startError, setStartError] = useState<string>()
  const [needAdmin, setNeedAdmin] = useState(false)

  const start = async () => {
    setStarting(true)
    setStartError(undefined)
    try {
      await apiSend('POST', `/v1/incidents/${id}/investigations`)
      list.refresh()
    } catch (e) {
      if (e instanceof ApiError && (e.status === 401 || e.status === 403)) setNeedAdmin(true)
      else setStartError((e as Error).message)
    } finally {
      setStarting(false)
    }
  }

  if (list.data === undefined) {
    return <p className="muted">{list.error ? `Could not load investigations: ${list.error.message}` : 'Loading…'}</p>
  }
  const { enabled, model } = list.data
  if (!enabled) {
    return (
      <p className="muted">
        AI investigation is off. Set <code>ANTHROPIC_API_KEY</code> before starting the stack (for example in <code>.env</code>), then
        run <code>docker compose up -d</code> again. The evidence-only report works without it.
      </p>
    )
  }
  const busy = latest?.state === 'pending' || latest?.state === 'running'
  const button = (
    <button className="primary" onClick={start} disabled={busy || starting}>
      {busy ? 'Investigating…' : latest ? 'Run again' : 'Run AI investigation'}
    </button>
  )
  const inv = detail.data && latest && detail.data.investigation_id === latest.investigation_id ? detail.data : undefined
  return (
    <>
      <p className="muted">
        Sends the evidence behind the other report to <code>{model}</code> and checks every citation in the answer against it. Takes about a
        minute and uses API credit.
      </p>
      <div className="ai-actions">
        {button}
        {startError && <span className="bad" role="alert">{startError}</span>}
        {busy && latest && (
          <span className="muted small" role="status">
            {latest.state === 'pending' ? (latest.attempts > 0 ? `Retrying (attempt ${latest.attempts} failed: ${latest.error})` : 'Queued…') : `Running, attempt ${latest.attempts}…`}
          </span>
        )}
      </div>
      {needAdmin && <AdminPrompt action="run an AI investigation" onDone={() => setNeedAdmin(false)} />}
      {latest?.state === 'failed' && (
        <p className="bad" role="alert">The investigation failed: {latest.error}</p>
      )}
      {inv?.report && (
        <>
          <ReportView r={inv.report} ev={inv.evidence} problems={inv.problems} warnings={inv.warnings} />
          <p className="note">
            Written by {inv.model} at {when(inv.created_at)} in {ms(inv.duration_ms)}
            {inv.input_tokens != null && ` (${inv.input_tokens.toLocaleString()} tokens in, ${(inv.output_tokens ?? 0).toLocaleString()} out)`}.{' '}
            {inv.model === 'stub'
              ? 'This is the test stub: the evidence-only report passed through the AI pipeline, not AI output.'
              : 'An AI report can be wrong even when every citation is valid; compare it with the evidence-only report.'}
          </p>
        </>
      )}
    </>
  )
}

function ReportView({ r, ev, problems, warnings = [] }: { r: Report; ev?: Evidence; problems: Problem[]; warnings?: Problem[] }) {
  return (
    <>
      <p className="report-summary">{r.summary}</p>

      <h3>What was affected</h3>
      <p>
        {r.observed_impact.text} <Cites ids={r.observed_impact.evidence_ids} ev={ev} />
      </p>

      {r.hypotheses.length > 0 && (
        <>
          <h3>Possible causes</h3>
          <ol className="hypotheses">
            {r.hypotheses.map((h, i) => (
              <li key={i}>
                <p>
                  {h.description} <span className="pill">{h.confidence} confidence</span>
                </p>
                <p className="muted">{h.reasoning}</p>
                <Cites ids={h.evidence_ids} ev={ev} />
              </li>
            ))}
          </ol>
        </>
      )}

      {!!ev?.exceptions?.length && (
        <>
          <h3>What the code reported</h3>
          <ul className="errors">
            {ev.exceptions.map((e) => (
              <ErrorItem key={e.example_id} e={e}>
                , in {e.requests.toLocaleString()} of the failing or slow requests <Cites ids={[e.example_id]} ev={ev} />
              </ErrorItem>
            ))}
          </ul>
        </>
      )}

      {r.recommended_checks.length > 0 && (
        <>
          <h3>What to check next</h3>
          <ul>
            {r.recommended_checks.map((c, i) => (
              <li key={i}>{c}</li>
            ))}
          </ul>
        </>
      )}

      {r.limitations.length > 0 && (
        <>
          <h3>What this report cannot see</h3>
          <ul className="muted">
            {r.limitations.map((l, i) => (
              <li key={i}>{l}</li>
            ))}
          </ul>
        </>
      )}

      {problems.length > 0 && (
        <div className="panel error" role="alert">
          <strong>Citation problems</strong>: this report cites evidence it was not given.
          <ul>
            {problems.map((p, i) => (
              <li key={i}>
                {p.field}: {p.message}
              </li>
            ))}
          </ul>
        </div>
      )}
      {warnings.length > 0 && (
        <div className="panel warn">
          <strong>Unverified numbers</strong>: these figures match nothing the evidence computed. They may be rounded or derived, or
          made up.
          <ul>
            {warnings.map((p, i) => (
              <li key={i}>
                {p.field}: {p.message}
              </li>
            ))}
          </ul>
        </div>
      )}
    </>
  )
}

function Basis({ ev, savedAt }: { ev: Evidence; savedAt: string | null }) {
  return (
    <p className="note">
      Computed by fixed rules, without AI, from what was recorded between {time(ev.from)} and {time(ev.to)}
      {ev.bad_spans > 0 && `: ${count(ev.bad_spans, 'failing or slow request')}`}
      {ev.logs.length > 0 && ` and ${count(ev.logs.length, 'kind')} of warning or error log`}.
      {savedAt && ` Saved at ${when(savedAt)}, when the incident had ended.`} A link shows where a claim comes from; it does not prove the
      explanation.
    </p>
  )
}

function Cites({ ids, ev }: { ids: string[] | null; ev?: Evidence }) {
  if (!ids?.length) return null // reports saved by older versions can hold null
  return (
    <span className="cites">
      {/* A model may cite a record twice. */}
      {[...new Set(ids)].map((id) => {
        const c = cite(id, ev)
        return c.to ? (
          <a key={id} className="cite" href={c.to} title={c.title}>
            {c.label}
          </a>
        ) : (
          <span key={id} className="cite" title={c.title}>
            {c.label}
          </span>
        )
      })}
    </span>
  )
}
