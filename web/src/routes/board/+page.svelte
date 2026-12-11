<script lang="ts">
	import { onMount } from 'svelte';
	import { invalidate } from '$app/navigation';
	import {
		formatAge,
		freshnessLabels,
		lastReadingText,
		needsRefresh,
		reasonLabels,
		summarize,
		urgency,
		type StreamEvent
	} from '#lib/board.ts';
	import { formatUtc, statusLabels } from '#lib/shipments.ts';
	import type { PageData } from './$types';

	let { data }: { data: PageData } = $props();

	type Live = 'connecting' | 'live' | 'reconnecting' | 'signed_out' | 'unavailable';
	let live = $state<Live>('connecting');
	let lastEvent = $state<string | null>(null);

	const counts = $derived(summarize(data.board.entries));
	const orgQ = $derived(`org=${encodeURIComponent(data.org.slug)}`);
	const liveText: Record<Live, string> = {
		connecting: 'Connecting to live updates…',
		live: 'Live: the board updates when alerts, shipments or cases change.',
		reconnecting: 'Live updates interrupted, reconnecting. The board still refreshes every 30 seconds.',
		signed_out: 'Your session ended. Sign in again for live updates.',
		unavailable: 'Live updates are unavailable. The board refreshes every 30 seconds.'
	};

	onMount(() => {
		let es: EventSource | null = null;
		let pending: ReturnType<typeof setTimeout> | null = null;
		let reopen: ReturnType<typeof setTimeout> | null = null;
		let failures = 0;

		// Notices often come in bursts (one evaluation touches several alerts):
		// refetch once per burst.
		const refresh = () => {
			if (pending) return;
			pending = setTimeout(() => {
				pending = null;
				void invalidate('app:board');
			}, 300);
		};

		const open = () => {
			es = new EventSource(`/board/stream?${orgQ}`);
			const on = (name: StreamEvent) =>
				es!.addEventListener(name, (ev) => {
					failures = 0;
					live = 'live';
					lastEvent = new Date().toISOString();
					if (needsRefresh(name)) refresh();
					if (name === 'end') {
						const reason = (() => {
							try {
								return String(JSON.parse((ev as MessageEvent).data).reason);
							} catch {
								return '';
							}
						})();
						es?.close();
						if (reason === 'session_ended' || reason === 'access_revoked') {
							live = 'signed_out';
							void invalidate('app:board');
							return;
						}
						live = 'reconnecting';
						reopen = setTimeout(open, 1000);
					}
				});
			(['ready', 'change', 'resync', 'heartbeat', 'end'] as const).forEach(on);
			es.onerror = () => {
				failures++;
				if (es?.readyState === EventSource.CLOSED) {
					// The dashboard answered with an error status (signed out,
					// no access, API down): EventSource gives up, so retry later.
					live = failures > 3 ? 'unavailable' : 'reconnecting';
					reopen = setTimeout(open, Math.min(30_000, 2_000 * failures));
				} else {
					live = 'reconnecting';
				}
			};
		};
		open();

		// Data age moves even when nothing changes.
		const tick = setInterval(() => void invalidate('app:board'), 30_000);
		return () => {
			es?.close();
			clearInterval(tick);
			if (pending) clearTimeout(pending);
			if (reopen) clearTimeout(reopen);
		};
	});
</script>

<svelte:head>
	<title>Board · ColdTrace</title>
</svelte:head>

<h1>Dispatcher board</h1>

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

<p class="live live-{live}" role="status" aria-live="polite">
	<span class="dot" aria-hidden="true"></span>
	{liveText[live]}
	<small>Board as of {formatUtc(data.board.generatedAt)}{#if lastEvent}; last live signal {formatUtc(lastEvent)}{/if}.</small>
</p>

<p class="summary">
	<strong>{counts.critical}</strong> need action now · <strong>{counts.warning}</strong> without current data ·
	<strong>{counts.watch}</strong> to watch · <strong>{counts.calm}</strong> on track.
	<small>
		Fresh means a reading within {formatAge(data.board.policy.freshWithinSeconds)}; stale means none for over
		{formatAge(data.board.policy.staleAfterSeconds)}.
	</small>
</p>
{#if data.board.truncated}
	<p role="alert">Only the first 500 shipments are shown.</p>
{/if}

{#if data.board.entries.length === 0}
	<p class="card">No planned, in-transit or delivered shipments.</p>
{:else}
	<ol class="board" aria-label="Shipments, most urgent first">
		{#each data.board.entries as e (e.shipmentId)}
			<li class="board-card urgency-{urgency(e.tier)}">
				<div class="board-head">
					<a href="/shipments/{e.shipmentId}?{orgQ}"><strong>{e.reference}</strong></a>
					<span class="chip chip-status-{e.status}">{statusLabels[e.status]}</span>
					<span class="badge fresh-{e.freshness}" title="Newest reading of the sensors assigned now">
						{freshnessLabels[e.freshness]}
					</span>
				</div>
				<p class="muted"><code>{e.profileCode}</code> {e.profileName} · planned end {formatUtc(e.plannedEnd)}</p>
				<p>{lastReadingText(e)}</p>
				{#if e.reasons.length > 0}
					<ul class="reasons">
						{#each e.reasons as r (r)}<li>{reasonLabels[r]}</li>{/each}
					</ul>
				{/if}
				<p class="counts">
					{#if e.openAlerts > 0}
						<span class="count-alert">{e.openAlerts} open alert{e.openAlerts === 1 ? '' : 's'}{#if e.maxEscalation > 0}, escalation level {e.maxEscalation}{/if}</span>
						{#if e.oldestOpenAlertAt}<small>oldest since {formatUtc(e.oldestOpenAlertAt)}</small>{/if}
					{/if}
					{#if e.acknowledgedAlerts > 0}<span>{e.acknowledgedAlerts} acknowledged</span>{/if}
					{#if e.cases > 0}<span>{e.cases} case{e.cases === 1 ? '' : 's'}</span>{/if}
				</p>
			</li>
		{/each}
	</ol>
{/if}
