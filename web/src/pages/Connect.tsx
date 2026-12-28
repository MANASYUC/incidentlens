import { useState } from 'react'
import { apiGet } from '../api/client'
import { useSession } from '../api/session'
import type { IngestionStats, ServicesResponse } from '../api/types'
import { usePoll } from '../api/usePoll'
import { Mark } from '../components/Marks'
import { PageHeader } from '../components/Status'
import { count } from '../format'
import { names } from '../lib/status'
import { href } from '../router'

// Connect shows the settings an app needs to report here. In the release the
// dashboard's own address also takes telemetry; the development stack takes
// it on a port of its own, without a token.
export function Connect() {
  const { session } = useSession()
  const auth = session?.auth_required ?? false
  const endpoint = auth ? `${window.location.origin}/otlp` : `${window.location.protocol}//${window.location.hostname}:4318`
  const env = [
    'export OTEL_SERVICE_NAME=my-service',
    `export OTEL_EXPORTER_OTLP_ENDPOINT=${endpoint}`,
    'export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf',
    ...(auth ? ['export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20<INGEST_TOKEN>"'] : []),
    'export OTEL_RESOURCE_ATTRIBUTES=service.version=1.0.0,deployment.environment.name=production',
  ].join('\n')
  const local = ['localhost', '127.0.0.1'].includes(window.location.hostname)
  return (
    <>
      <PageHeader title="Connect an app" sub="Any app that sends OpenTelemetry traces over HTTP works. IncidentLens needs no agent of its own." />
      <Arriving />
      <section className="panel prose">
        <h2>Tell the app where to report</h2>
        <p>Set these before starting it, with a name of its own for each service.</p>
        <Snippet text={env} />
        {auth && <p>Replace <code>&lt;INGEST_TOKEN&gt;</code> with the value from the server's <code>deploy/.env</code> file. It can send telemetry and nothing else.</p>}
        <p>
          Change the version with every release: when trouble starts right after one, the incident report says so and compares the two. Any environment other than
          production, such as <code>staging</code>, is watched separately. Both are optional.
        </p>
        {local && <p>If the app runs in a container on this machine, use <code>host.docker.internal</code> in place of <code>{window.location.hostname}</code>.</p>}
      </section>
      <section className="panel prose">
        <h2>If the app has no OpenTelemetry yet</h2>
        <p>These add it without changing the app's code.</p>
        <h3>Node.js</h3>
        <Snippet text={'npm install @opentelemetry/api @opentelemetry/auto-instrumentations-node\nnode --require @opentelemetry/auto-instrumentations-node/register app.js'} />
        <h3>Python</h3>
        <Snippet text={'pip install opentelemetry-distro opentelemetry-exporter-otlp-proto-http\nopentelemetry-bootstrap -a install\nopentelemetry-instrument python app.py'} />
        <p>
          Other languages: <a href="https://opentelemetry.io/docs/zero-code/" target="_blank" rel="noreferrer">OpenTelemetry's own guide</a>. Apps that can only
          send gRPC need an OpenTelemetry Collector in between.
        </p>
      </section>
      <section className="panel prose">
        <h2>What to expect</h2>
        <p>
          A service appears a few seconds after its first request. Health is judged from the requests it serves, so an app without traffic shows as
          "Low traffic" or "No data". Exceptions the app records, with their stack traces, and error logs show up in its traces and in incident reports.
        </p>
      </section>
    </>
  )
}

function Arriving() {
  const ingestion = usePoll((signal) => apiGet<IngestionStats>('/v1/ingestion', undefined, signal), [], 3000)
  const services = usePoll((signal) => apiGet<ServicesResponse>('/v1/services', { minutes: 5 }, signal), [], 3000)
  if (!ingestion.data || !services.data) return null
  const now = services.data.services.filter((s) => s.instrumented && s.requests > 0).map((s) => s.name)
  const n = ingestion.data.items_last_5m
  return (
    <p className="arriving" role="status">
      <Mark tone={n > 0 ? 'good' : 'muted'} />{' '}
      {n > 0
        ? <>{count(n, 'record')} received in the last 5 minutes{now.length > 0 && <>, from {names(now, 5)}</>}. <a href={href('')}>See them</a></>
        : 'Nothing has arrived in the last 5 minutes. This line changes as soon as something does.'}
    </p>
  )
}

function Snippet({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)
  const copy = async () => {
    await navigator.clipboard.writeText(text)
    setCopied(true)
    window.setTimeout(() => setCopied(false), 2000)
  }
  return (
    <div className="snippet">
      <pre tabIndex={0}><code>{text}</code></pre>
      {/* Browsers offer the clipboard only over HTTPS and on localhost. */}
      {window.isSecureContext && <button onClick={copy}>{copied ? 'Copied' : 'Copy'}</button>}
    </div>
  )
}
