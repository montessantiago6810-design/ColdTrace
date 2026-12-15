<script lang="ts">
	import CaseChart from '#lib/CaseChart.svelte';
	import DraftPanel from '#lib/DraftPanel.svelte';
	import { shortHash } from '#lib/cases.ts';
	import { formatTemp, formatUtc } from '#lib/shipments.ts';
	import type { ActionData, PageData } from './$types';

	let { data, form }: { data: PageData; form: ActionData } = $props();
	const c = $derived(data.case);
	const snap = $derived(c.snapshot);
	const orgQ = $derived(`org=${encodeURIComponent(data.org.slug)}`);
	const alertOfCase = $derived(snap?.alerts.find((a) => a.id === c.alertId) ?? null);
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
	message={form && 'message' in form && typeof form.message === 'string' ? form.message : null}
	requestId={form && 'requestId' in form && typeof form.requestId === 'string' ? form.requestId : null}
/>

<style>
	.note {
		white-space: pre-line;
	}
</style>
