<script lang="ts">
	import { enhance } from '$app/forms';
	import { invalidate } from '$app/navigation';
	import { formatUtc } from '#lib/shipments.ts';
	import { ago, checkLabels, deadJobLabel, dropShare, formatLag, statusLabels } from '#lib/pipeline.ts';
	import type { ActionData, PageData } from './$types';

	let { data, form }: { data: PageData; form: ActionData } = $props();

	type Result = { message?: string; requestId?: string; retried?: number };
	const result = $derived((form ?? null) as Result | null);
	const p = $derived(data.pipeline);
	const now = $derived(p.generatedAt);

	// The figures come from the database at load time; refresh every 30 s.
	$effect(() => {
		const t = setInterval(() => invalidate('app:pipeline'), 30_000);
		return () => clearInterval(t);
	});
</script>

<svelte:head>
	<title>Pipeline · ColdTrace</title>
</svelte:head>

<h1>Pipeline health</h1>

{#if data.orgs.length > 1}
	<form method="GET" class="org-picker">
		<label>
			Organization
			<select name="org" value={data.org.slug}>
				{#each data.orgs as o (o.slug)}
					<option value={o.slug}>{o.name}</option>
				{/each}
			</select>
		</label>
		<button type="submit">Show</button>
	</form>
{/if}

<p class="overall overall-{p.status}" role="status">
	<strong>{data.org.name}: {statusLabels[p.status]}</strong>
	<small>as of {formatUtc(p.generatedAt)}</small>
</p>

{#if result?.message}
	<p role="alert" class="status-down">
		{result.message}
		{#if result.requestId}<small>(request {result.requestId})</small>{/if}
	</p>
{/if}
{#if result?.retried}
	<p role="status" class="status-ok">Notification {result.retried} is queued again and will be sent on the next pass.</p>
{/if}

<ul class="checks">
	{#each p.checks as c (c.id)}
		<li class="check check-{c.status}" data-check={c.id}>
			<span class="badge">{statusLabels[c.status]}</span>
			<strong>{checkLabels[c.id] ?? c.id}</strong>
			<span>{c.message}</span>
		</li>
	{/each}
</ul>

<section aria-labelledby="ingest-h">
	<h2 id="ingest-h">Ingestion</h2>
	<dl class="figures">
		<div><dt>Last reading received</dt><dd>{ago(p.ingest.lastReceivedAt, now)}</dd></div>
		<div><dt>Live readings (last {Math.round(p.policy.liveWindowSeconds / 60)} min)</dt><dd>{p.ingest.liveReadings}</dd></div>
		<div><dt>Delay, median</dt><dd>{formatLag(p.ingest.lagP50Ms)}</dd></div>
		<div><dt>Delay, 95th percentile</dt><dd>{formatLag(p.ingest.lagP95Ms)}</dd></div>
		<div><dt>Received in 24 h</dt><dd>{p.ingest.last24h.received}</dd></div>
		<div><dt>Dropped in 24 h</dt><dd>{p.ingest.last24h.dropped} ({dropShare(p.ingest.last24h)})</dd></div>
		<div><dt>Duplicates ignored in 24 h</dt><dd>{p.ingest.last24h.duplicates}</dd></div>
	</dl>
	{#if p.ingest.hours.length > 0}
		<table>
			<caption>Readings per hour (UTC), last 24 hours</caption>
			<thead>
				<tr><th scope="col">Hour</th><th scope="col">Received</th><th scope="col">Stored</th><th scope="col">Duplicates</th><th scope="col">Dropped</th></tr>
			</thead>
			<tbody>
				{#each p.ingest.hours as h (h.hour)}
					<tr class:dropped={h.dropped > 0}>
						<th scope="row">{h.hour.slice(11, 16)}</th>
						<td>{h.received}</td>
						<td>{h.inserted}</td>
						<td>{h.duplicates}</td>
						<td>{h.dropped}</td>
					</tr>
				{/each}
			</tbody>
		</table>
	{/if}
	<p class="hint">Dropped readings came from a device that is unknown in this organization or was revoked.</p>
</section>

<section aria-labelledby="eval-h">
	<h2 id="eval-h">Rule evaluation</h2>
	<dl class="figures">
		<div><dt>Assignments evaluated live</dt><dd>{p.evaluator.liveAssignments}</dd></div>
		<div><dt>Least recently evaluated</dt><dd>{ago(p.evaluator.oldestCheckAt, now)}</dd></div>
		<div><dt>Not evaluated yet</dt><dd>{p.evaluator.neverChecked}</dd></div>
		<div>
			<dt>Largest watermark delay</dt>
			<dd>{p.evaluator.maxWatermarkLagSeconds === null ? '—' : formatLag(p.evaluator.maxWatermarkLagSeconds * 1000)}</dd>
		</div>
	</dl>
	<p class="hint">The watermark trails the newest reading by the allowed lateness on purpose, so a few minutes is normal.</p>
</section>

<section aria-labelledby="notify-h">
	<h2 id="notify-h">Notifications</h2>
	<dl class="figures">
		<div><dt>Waiting to be queued</dt><dd>{p.outbox.pending}{#if p.outbox.oldestAt} (oldest {ago(p.outbox.oldestAt, now)}){/if}</dd></div>
		<div><dt>Queued</dt><dd>{p.jobs.queued} ({p.jobs.retrying} after a failure)</dd></div>
		<div><dt>Being sent</dt><dd>{p.jobs.running}</dd></div>
		<div><dt>Failed for good</dt><dd>{p.jobs.dead}</dd></div>
	</dl>
	{#if p.jobs.recentDead.length > 0}
		<table>
			<caption>Notifications that failed every attempt (newest first)</caption>
			<thead>
				<tr>
					<th scope="col">Notification</th><th scope="col">Attempts</th><th scope="col">Last error</th><th scope="col">Gave up</th>
					{#if data.canRetry}<th scope="col"><span class="visually-hidden">Action</span></th>{/if}
				</tr>
			</thead>
			<tbody>
				{#each p.jobs.recentDead as j (j.id)}
					<tr>
						<th scope="row">{deadJobLabel(j)} <small>#{j.id}</small></th>
						<td>{j.attempts}</td>
						<td><code>{j.lastError}</code></td>
						<td>{formatUtc(j.finishedAt)}</td>
						{#if data.canRetry}
							<td>
								<form method="POST" action="?/retry" use:enhance>
									<input type="hidden" name="org" value={data.org.slug} />
									<input type="hidden" name="jobId" value={j.id} />
									<button type="submit">Retry</button>
								</form>
							</td>
						{/if}
					</tr>
				{/each}
			</tbody>
		</table>
	{/if}
</section>

<section aria-labelledby="devices-h">
	<h2 id="devices-h">Sensors on shipments in transit</h2>
	<p>
		{p.devices.watched} watched, {p.devices.staleCount} quiet for more than {Math.round(p.policy.staleAfterSeconds / 60)} min.
	</p>
	{#if p.devices.stale.length > 0}
		<table>
			<caption>Quiet sensors{p.devices.staleCount > p.devices.stale.length ? ` (first ${p.devices.stale.length})` : ''}</caption>
			<thead><tr><th scope="col">Sensor</th><th scope="col">Shipment</th><th scope="col">Last reading</th></tr></thead>
			<tbody>
				{#each p.devices.stale as d (d.deviceId + d.shipmentId)}
					<tr>
						<th scope="row">{d.serial}</th>
						<td><a href="/shipments/{d.shipmentId}?org={encodeURIComponent(data.org.slug)}">{d.shipmentReference}</a></td>
						<td>{d.lastReadingAt ? `${formatUtc(d.lastReadingAt)} (${ago(d.lastReadingAt, now)})` : 'never'}</td>
					</tr>
				{/each}
			</tbody>
		</table>
	{/if}
</section>

<style>
	.overall {
		padding: 0.6rem 0.9rem;
		border-left: 0.4rem solid #6b7280;
		background: #f3f4f6;
	}
	.overall-ok {
		border-color: #15803d;
	}
	.overall-warning {
		border-color: #b45309;
		background: #fffbeb;
	}
	.overall-critical {
		border-color: #b91c1c;
		background: #fef2f2;
	}
	.checks {
		list-style: none;
		padding: 0;
		display: grid;
		gap: 0.4rem;
	}
	.check {
		display: grid;
		grid-template-columns: 9rem 12rem 1fr;
		gap: 0.6rem;
		align-items: baseline;
	}
	.badge {
		font-size: 0.85rem;
		font-weight: 600;
		padding: 0.1rem 0.4rem;
		border-radius: 0.3rem;
		background: #e5e7eb;
		text-align: center;
	}
	.check-ok .badge {
		background: #dcfce7;
		color: #14532d;
	}
	.check-warning .badge {
		background: #fef3c7;
		color: #78350f;
	}
	.check-critical .badge {
		background: #fee2e2;
		color: #7f1d1d;
	}
	.figures {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(12rem, 1fr));
		gap: 0.5rem 1rem;
	}
	.figures dt {
		font-size: 0.85rem;
		color: #4b5563;
	}
	.figures dd {
		margin: 0;
		font-weight: 600;
	}
	tr.dropped td:last-child {
		color: #b45309;
		font-weight: 600;
	}
	.hint {
		font-size: 0.85rem;
		color: #4b5563;
	}
	.visually-hidden {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip: rect(0 0 0 0);
		white-space: nowrap;
	}
	@media (max-width: 40rem) {
		.check {
			grid-template-columns: 1fr;
		}
	}
</style>
