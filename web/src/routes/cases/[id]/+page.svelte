<script lang="ts">
	import CaseChart from '#lib/CaseChart.svelte';
	import DraftPanel from '#lib/DraftPanel.svelte';
	import { shortHash } from '#lib/cases.ts';
	import { decisionLabel, decisions } from '#lib/dispositions.ts';
	import { formatTemp, formatUtc } from '#lib/shipments.ts';
	import type { ActionData, PageData } from './$types';

	let { data, form }: { data: PageData; form: ActionData } = $props();
	const c = $derived(data.case);
	const snap = $derived(c.snapshot);
	const orgQ = $derived(`org=${encodeURIComponent(data.org.slug)}`);
	const alertOfCase = $derived(snap?.alerts.find((a) => a.id === c.alertId) ?? null);
	const disp = $derived(data.disposition);
	const dispForm = $derived(form && 'action' in form && form.action === 'dispose' ? form : null);
	const draftForm = $derived(form && !('action' in form && form.action === 'dispose') ? form : null);
	const field = (k: string): string | null =>
		dispForm && k in dispForm && typeof (dispForm as Record<string, unknown>)[k] === 'string'
			? ((dispForm as Record<string, unknown>)[k] as string)
			: null;
</script>

<svelte:head>
	<title>{c.reference} · Cases · ColdTrace</title>
</svelte:head>

<p><a href="/cases?{orgQ}">← Cases</a></p>
<h1>{c.reference}: {c.title}</h1>

<section class="card" aria-labelledby="integrity">
	<h2 id="integrity">Evidence snapshot</h2>
	{#if c.verified}
		<p class="verified" role="status">✓ Verified: the stored snapshot matches its SHA-256.</p>
	{:else}
		<p class="not-verified" role="alert">
			✗ Not verified: the stored snapshot does not match its SHA-256 (or is not in the expected format). Do not rely on it; report it to
			quality assurance.
		</p>
	{/if}
	<dl class="facts">
		<dt>SHA-256</dt>
		<dd><code class="hash">{c.snapshotSha256}</code></dd>
		<dt>Format</dt>
		<dd><code>{c.snapshotFormat}</code>, {c.snapshotBytes.toLocaleString('en')} bytes, {c.readings} readings</dd>
		<dt>Opened</dt>
		<dd>{formatUtc(c.createdAt)} by {c.createdByName}</dd>
		<dt>Shipment</dt>
		<dd><a href="/shipments/{c.shipmentId}?{orgQ}">{c.shipmentReference}</a></dd>
		{#if c.note}
			<dt>Note</dt>
			<dd class="note">{c.note}</dd>
		{/if}
	</dl>
	<p>
		<a href="/cases/{c.id}/snapshot?{orgQ}" download>Download the snapshot</a>
		<small>(check it with <code>sha256sum {c.reference}-snapshot.json</code>; it must print {shortHash(c.snapshotSha256)})</small>
	</p>
	{#if c.verified}
		<p>
			<a href="/cases/{c.id}/report?{orgQ}" download>Download the shipment report (CSV)</a>
			<small>time out of range, MKT and every reading per sensor, recomputed from this snapshot</small>
		</p>
	{/if}
</section>

<section class="card" aria-labelledby="disposition">
	<h2 id="disposition">QA disposition</h2>
	{#if disp}
		{#if !disp.recordIntact}
			<p class="not-verified" role="alert">✗ This record no longer matches its SHA-256. Report it to quality assurance.</p>
		{/if}
		<dl class="facts">
			<dt>Decision</dt>
			<dd><strong>{decisionLabel(disp.decision)}</strong></dd>
			<dt>Rationale</dt>
			<dd class="note">{disp.rationale}</dd>
			<dt>Signed</dt>
			<dd>{formatUtc(disp.decidedAt)} by {disp.decidedByName} (password re-entered {formatUtc(disp.reauthenticatedAt)})</dd>
			<dt>Evidence</dt>
			<dd>snapshot <code>{shortHash(disp.snapshotSha256)}</code></dd>
			<dt>Record SHA-256</dt>
			<dd><code class="hash">{disp.recordSha256}</code></dd>
		</dl>
		<p><small>A disposition is final. It cannot be edited or replaced.</small></p>
	{:else if !data.dispositionLoaded}
		<p role="status">The disposition could not be loaded.</p>
	{:else if !data.canDispose}
		<p>No disposition yet. Quality reviewers record it here.</p>
	{:else if !c.verified}
		<p>No disposition can be recorded on a snapshot that fails its hash check.</p>
	{:else}
		<form method="POST" action="?/dispose" class="dispose">
			<input type="hidden" name="org" value={data.org.slug} />
			<input type="hidden" name="snapshotSha256" value={c.snapshotSha256} />
			<fieldset>
				<legend>Decision on the evidence snapshot <code>{shortHash(c.snapshotSha256)}</code></legend>
				{#each decisions as d (d.value)}
					<label>
						<input type="radio" name="decision" value={d.value} required checked={field('decision') === d.value} />
						<strong>{d.label}</strong> — {d.hint}
					</label>
				{/each}
			</fieldset>
			<label for="rationale">Rationale</label>
			<textarea id="rationale" name="rationale" rows="4" maxlength="2000" required>{field('rationale') ?? ''}</textarea>
			<label for="password">Re-enter your password to sign</label>
			<input id="password" name="password" type="password" autocomplete="current-password" required />
			{#if dispForm && 'message' in dispForm && dispForm.message}
				<p class="not-verified" role="alert">
					{dispForm.message}
					{#if field('requestId')}<small>(request {field('requestId')})</small>{/if}
				</p>
			{/if}
			<button type="submit">Record the final decision</button>
			<p><small>The decision is final: it is stored with your name, the time and the snapshot hash, and cannot be changed.</small></p>
		</form>
	{/if}
</section>

{#if snap}
	<section class="card" aria-labelledby="context">
		<h2 id="context">At capture time ({formatUtc(snap.capturedAt)})</h2>
		<dl class="facts">
			<dt>Shipment status</dt>
			<dd>{snap.shipment.status.replace('_', ' ')}</dd>
			<dt>Product profile</dt>
			<dd>
				<code>{snap.profile.code}</code> {snap.profile.name}, version {snap.profile.version}: {formatTemp(snap.profile.minCMilli)} to
				{formatTemp(snap.profile.maxCMilli)}, at most {snap.profile.maxExcursionMin} min per excursion and {snap.profile.maxCumulativeMin} min
				in total
			</dd>
			{#if alertOfCase}
				<dt>Alert</dt>
				<dd>
					<code>{alertOfCase.ruleId}</code>, {formatUtc(alertOfCase.episodeStart)} → {formatUtc(alertOfCase.episodeEnd)}, {alertOfCase.status}
					{#if alertOfCase.escalationLevel > 0}(escalation level {alertOfCase.escalationLevel}){/if}
				</dd>
			{/if}
			<dt>Sensors</dt>
			<dd>
				{#each snap.assignments as a (a.id)}
					<div>
						<code>{a.deviceSerial}</code> {a.deviceName}: {formatUtc(a.from)} → {a.to ? formatUtc(a.to) : 'open'}, {a.readings.length} readings
						{#if a.evaluation}
							· evaluation #{a.evaluation.id} ({a.evaluation.result.engineVersion}, gap threshold {a.evaluation.gapThresholdMin} min)
						{:else}
							· not evaluated yet
						{/if}
					</div>
				{/each}
			</dd>
			<dt>Alerts on the shipment</dt>
			<dd>{snap.alerts.length}</dd>
		</dl>
	</section>

	<CaseChart snapshot={snap} />
{/if}

<DraftPanel
	facts={data.facts}
	drafts={data.drafts}
	aiEnabled={data.aiEnabled}
	canRequest={data.canRequest}
	canReview={data.canReview}
	orgSlug={data.org.slug}
	message={draftForm && 'message' in draftForm && typeof draftForm.message === 'string' ? draftForm.message : null}
	requestId={draftForm && 'requestId' in draftForm && typeof draftForm.requestId === 'string' ? draftForm.requestId : null}
/>

<style>
	.note {
		white-space: pre-line;
	}
	.dispose {
		display: grid;
		gap: 0.5rem;
		max-width: 40rem;
	}
	.dispose fieldset label {
		display: block;
	}
</style>
