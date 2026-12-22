import { apiGet } from '../api/client'
import type { Evidence, ReportResponse } from '../api/types'
import { usePoll } from '../api/usePoll'
import { cite } from '../lib/report'

// Investigation shows the evidence-only report for an incident. Every claim
// carries links to the records it was computed from.
export function Investigation({ id, active }: { id: number; active: boolean }) {
  // Recomputed by the API on each request; refresh slowly while the
  // incident is still collecting telemetry, once when it is resolved.
  const rep = usePoll(
    (signal) => apiGet<ReportResponse>(`/v1/incidents/${id}/report`, undefined, signal),
    [id],
    active ? 15000 : 0,
  )
  if (rep.data === undefined) {
    return (
      <section className="panel investigation">
        <h2>Investigation</h2>
        <p className="muted">{rep.error ? `Could not load the report: ${rep.error.message}` : 'Reading the evidence…'}</p>
      </section>
    )
  }
  const { report: r, evidence: ev, problems } = rep.data
  return (
    <section className="panel investigation" aria-label="Investigation">
      <h2>
        Investigation <span className="muted small">computed from telemetry only, no AI</span>
      </h2>
      <p className="report-summary">{r.summary}</p>

      <h3>Observed impact</h3>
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
                  <span className={`pill conf-${h.confidence}`}>{h.confidence} confidence</span> {h.description}
                </p>
                <p className="muted small">{h.reasoning}</p>
                <Cites ids={h.evidence_ids} ev={ev} />
              </li>
            ))}
          </ol>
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

      <h3>What this report cannot see</h3>
      <ul className="limitations muted">
        {r.limitations.map((l, i) => (
          <li key={i}>{l}</li>
        ))}
      </ul>

      {problems.length > 0 && (
        <p className="pill bad" role="alert">
          {problems.length} citation problem(s): {problems.map((p) => `${p.field} ${p.message}`).join('; ')}
        </p>
      )}
      <p className="note">
        Built from {ev.bad_spans} failing or slow requests and {ev.logs.length} distinct warning or error messages between{' '}
        {new Date(ev.from).toLocaleTimeString()} and {new Date(ev.to).toLocaleTimeString()}. A cited record shows where a
        claim comes from; it does not prove the explanation.
      </p>
    </section>
  )
}

function Cites({ ids, ev }: { ids: string[]; ev: Evidence }) {
  if (ids.length === 0) return null
  return (
    <span className="cites">
      {ids.map((id) => {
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
