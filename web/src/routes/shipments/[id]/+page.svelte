<script lang="ts">
	import { enhance } from '$app/forms';
	import ReadingsChart from '#lib/ReadingsChart.svelte';
	import { shortHash, type CaseForm } from '#lib/cases.ts';
	import {
		formatTemp,
		formatUtc,
		periodLabel,
		resolutionLabels,
		resolutions,
		statusLabels,
		type AssignmentForm
	} from '#lib/shipments.ts';
	import type { ActionData, PageData } from './$types';

	let { data, form }: { data: PageData; form: ActionData } = $props();

	type Result = {
		action?: 'assign' | 'end' | 'openCase';
		caseValues?: CaseForm;
		caseFields?: Record<string, string>;
		values?: AssignmentForm;
		fields?: Record<string, string>;
		message?: string;
		requestId?: string;
		assigned?: { serial: string };
		ended?: { serial: string; withdrawn: boolean };
	};
	const result = $derived((form ?? null) as Result | null);
	const values = $derived(result?.action === 'assign' ? result.values : undefined);
	const fields = $derived(result?.action === 'assign' ? (result.fields ?? {}) : {});
	const caseValues = $derived(result?.action === 'openCase' ? result.caseValues : undefined);
	const caseFields = $derived(result?.action === 'openCase' ? (result.caseFields ?? {}) : {});
	const casedAlerts = $derived(new Set((data.cases ?? []).map((c) => c.alertId).filter((id) => id !== null)));
	const s = $derived(data.shipment);
	const limits = $derived(s.profile.limits);
	const orgQ = $derived(`org=${encodeURIComponent(data.org.slug)}`);
	const running = (a: { status: string; to: string | null }) =>
		a.status === 'active' && (a.to === null || Date.parse(a.to) > Date.now());

	function confirmEnd(event: SubmitEvent, serial: string) {
		if (!confirm(`End the assignment of ${serial}? Readings after now no longer count for this shipment.`)) event.preventDefault();
	}
</script>

<svelte:head>
	<title>{s.reference} · Shipments · ColdTrace</title>
</svelte:head>

<p><a href="/shipments?{orgQ}">← Shipments</a></p>
<h1>{s.reference} <span class="chip chip-status-{s.status}">{statusLabels[s.status]}</span></h1>

{#if result?.message}
	<p role="alert">
		{result.message}
		{#if result.requestId}<small>(request {result.requestId})</small>{/if}
	</p>
{/if}
{#if result?.assigned}<p role="status" class="status-ok">{result.assigned.serial} is assigned to this shipment.</p>{/if}
{#if result?.ended}
	<p role="status" class="status-ok">
		{result.ended.serial}: {result.ended.withdrawn ? 'assignment withdrawn before it started.' : 'assignment ended now.'}
	</p>
{/if}

<section class="card" aria-labelledby="overview">
	<h2 id="overview">Overview</h2>
	<dl class="facts">
		<dt>Planned</dt>
		<dd>{formatUtc(s.plannedStart)} → {formatUtc(s.plannedEnd)}</dd>
		<dt>Started</dt>
		<dd>{formatUtc(s.actualStart)}</dd>
		<dt>Delivered</dt>
		<dd>{formatUtc(s.actualEnd)}</dd>
		{#if s.canceledAt}
			<dt>Canceled</dt>
			<dd>{formatUtc(s.canceledAt)} — {s.cancelReason}</dd>
		{/if}
		<dt>Product profile</dt>
		<dd>
			<code>{s.profile.code}</code> {s.profile.name}, version {s.profile.version}
			{#if s.profile.latestVersion > s.profile.version}
				<em>(the profile now has version {s.profile.latestVersion}; this shipment keeps version {s.profile.version})</em>
			{/if}
		</dd>
		<dt>Limits</dt>
		<dd>
			{formatTemp(limits.minCMilli)} to {formatTemp(limits.maxCMilli)}; one excursion at most {limits.maxExcursionMin} min, in total at most
			{limits.maxCumulativeMin} min{limits.mktLimitCMilli !== null ? `; MKT ≤ ${formatTemp(limits.mktLimitCMilli)}` : ''}
		</dd>
	</dl>
</section>

<section aria-labelledby="readings">
	<h2 id="readings">Temperature</h2>
	<nav aria-label="Resolution" class="segmented">
		{#each resolutions as r (r)}
			<a href="?{orgQ}&resolution={r}" aria-current={data.resolution === r ? 'true' : undefined}>{resolutionLabels[r]}</a>
		{/each}
	</nav>
	{#if data.readings}
		<ReadingsChart readings={data.readings} />
	{:else}
		<p class="card" role="alert">Readings could not be loaded{data.readingsError ? `: ${data.readingsError}` : '.'}</p>
	{/if}
</section>

<section aria-labelledby="sensors">
	<h2 id="sensors">Sensors</h2>
	{#if s.assignments.length === 0}
		<p class="card">No sensor assigned yet: readings attach to a shipment only through an assignment.</p>
	{:else}
		<div class="table-wrap">
			<table>
				<caption class="visually-hidden">Sensor assignments, in start order</caption>
				<thead>
					<tr>
						<th scope="col">Sensor</th>
						<th scope="col">Period</th>
						{#if data.canWrite}<th scope="col"><span class="visually-hidden">Actions</span></th>{/if}
					</tr>
				</thead>
				<tbody>
					{#each s.assignments as a (a.id)}
						<tr class:revoked={a.status === 'withdrawn'}>
							<th scope="row"><code>{a.deviceSerial}</code> {a.deviceName}</th>
							<td>{periodLabel(a)}</td>
							{#if data.canWrite}
								<td>
									{#if running(a)}
										<form method="POST" action="?/end" use:enhance onsubmit={(e) => confirmEnd(e, a.deviceSerial)}>
											<input type="hidden" name="org" value={data.org.slug} />
											<input type="hidden" name="assignmentId" value={a.id} />
											<button type="submit" class="danger" aria-label="End assignment of {a.deviceSerial}">End</button>
										</form>
									{/if}
								</td>
							{/if}
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
	{/if}

	{#if data.canWrite}
		<div class="card">
			<h3>Assign a sensor</h3>
			{#if data.sensors.length === 0}
				<p>No active sensors are registered in {data.org.name}.</p>
			{:else}
				<form method="POST" action="?/assign" use:enhance novalidate>
					<input type="hidden" name="org" value={data.org.slug} />
					<label>
						Sensor
						<select name="deviceId" value={values?.deviceId ?? ''} aria-invalid={fields.deviceId ? 'true' : undefined} aria-describedby={fields.deviceId ? 'device-error' : undefined}>
							<option value="">Choose…</option>
							{#each data.sensors as d (d.id)}
								<option value={d.id}>{d.serial} — {d.displayName}</option>
							{/each}
						</select>
						{#if fields.deviceId}<span id="device-error" class="field-error">{fields.deviceId}</span>{/if}
					</label>
					<label>
						From (UTC, empty = now)
						<input name="from" type="datetime-local" value={values?.from ?? ''} aria-invalid={fields.from ? 'true' : undefined} aria-describedby={fields.from ? 'from-error' : undefined} />
						{#if fields.from}<span id="from-error" class="field-error">{fields.from}</span>{/if}
					</label>
					<label>
						Until (UTC, empty = until delivery)
						<input name="to" type="datetime-local" value={values?.to ?? ''} aria-invalid={fields.to ? 'true' : undefined} aria-describedby={fields.to ? 'to-error' : undefined} />
						{#if fields.to}<span id="to-error" class="field-error">{fields.to}</span>{/if}
					</label>
					<button type="submit">Assign</button>
				</form>
			{/if}
		</div>
	{/if}
</section>

{#if data.cases !== null || data.canOpenCase}
	<section aria-labelledby="cases">
		<h2 id="cases">Case files</h2>
		{#if data.cases && data.cases.length > 0}
			<ul class="card">
				{#each data.cases as c (c.id)}
					<li>
						<a href="/cases/{c.id}?{orgQ}">{c.reference}</a>: {c.title} — opened {formatUtc(c.createdAt)} by {c.createdByName},
						snapshot <code title={c.snapshotSha256}>{shortHash(c.snapshotSha256)}</code>
					</li>
				{/each}
			</ul>
		{:else if data.cases}
			<p class="card">No case has been opened for this shipment.</p>
		{/if}
		{#if data.canOpenCase}
			<div class="card">
				<h3>Open a case</h3>
				<p>Opening a case freezes the readings, rule evaluation, alerts and limits shown now, with a SHA-256 of the frozen data.</p>
				<form method="POST" action="?/openCase" novalidate>
					<input type="hidden" name="org" value={data.org.slug} />
					<label>
						Alert (optional)
						<select name="alertId" value={caseValues?.alertId ?? ''} aria-invalid={caseFields.alertId ? 'true' : undefined} aria-describedby={caseFields.alertId ? 'case-alert-error' : undefined}>
							<option value="">No specific alert</option>
							{#each data.alertOptions as a (a.id)}
								<option value={a.id} disabled={casedAlerts.has(a.id)}>
									{a.ruleText} since {formatUtc(a.episodeStart)} ({a.status}){casedAlerts.has(a.id) ? ' — has a case' : ''}
								</option>
							{/each}
						</select>
						{#if caseFields.alertId}<span id="case-alert-error" class="field-error">{caseFields.alertId}</span>{/if}
					</label>
					<label>
						Title
						<input name="title" maxlength="200" required value={caseValues?.title ?? ''} aria-invalid={caseFields.title ? 'true' : undefined} aria-describedby={caseFields.title ? 'case-title-error' : undefined} />
						{#if caseFields.title}<span id="case-title-error" class="field-error">{caseFields.title}</span>{/if}
					</label>
					<label>
						Note (optional)
						<textarea name="note" rows="3" maxlength="2000" aria-invalid={caseFields.note ? 'true' : undefined} aria-describedby={caseFields.note ? 'case-note-error' : undefined}>{caseValues?.note ?? ''}</textarea>
						{#if caseFields.note}<span id="case-note-error" class="field-error">{caseFields.note}</span>{/if}
					</label>
					<button type="submit">Open case</button>
				</form>
			</div>
		{/if}
	</section>
{/if}

<section aria-labelledby="route">
	<h2 id="route">Route</h2>
	<ol class="card legs">
		{#each s.legs as l (l.seq)}
			<li>{l.origin} → {l.destination} by {l.mode}, {formatUtc(l.plannedDeparture)} → {formatUtc(l.plannedArrival)}</li>
		{/each}
	</ol>
</section>

<section aria-labelledby="history">
	<h2 id="history">History</h2>
	<ol class="card">
		{#each s.events as e (e.version)}
			<li>{formatUtc(e.at)}: {e.action}{e.from ? ` (${e.from} → ${e.to})` : ''}{e.reason ? ` — ${e.reason}` : ''}</li>
		{/each}
	</ol>
</section>
