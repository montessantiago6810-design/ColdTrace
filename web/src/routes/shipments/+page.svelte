<script lang="ts">
	import ShipmentFilters from '#lib/ShipmentFilters.svelte';
	import { chipsFor, filterParams } from '#lib/filters.ts';
	import { formatUtc, statusLabels } from '#lib/shipments.ts';
	import type { ActionData, PageData } from './$types';

	let { data, form }: { data: PageData; form: ActionData } = $props();

	const filtered = $derived(chipsFor(data.filter).length > 0);
	const pageUrl = (cursor?: string) => {
		const q = filterParams(data.filter);
		q.set('org', data.org.slug);
		if (cursor) q.set('cursor', cursor);
		return `/shipments?${q}`;
	};
</script>

<svelte:head>
	<title>Shipments · ColdTrace</title>
</svelte:head>

<h1>Shipments</h1>

<ShipmentFilters org={data.org} orgs={data.orgs} current={data.filter} dropped={data.dropped} {form} />

{#if data.shipments.length === 0}
	<p class="card">{filtered ? 'No shipments match these filters.' : 'No shipments yet.'}</p>
{:else}
	<div class="table-wrap">
		<table>
			<caption class="visually-hidden">Shipments in {data.org.name}, newest first</caption>
			<thead>
				<tr>
					<th scope="col">Reference</th>
					<th scope="col">Status</th>
					<th scope="col">Planned</th>
					<th scope="col">Started</th>
					<th scope="col">Delivered</th>
				</tr>
			</thead>
			<tbody>
				{#each data.shipments as s (s.id)}
					<tr>
						<th scope="row"><a href="/shipments/{s.id}?org={encodeURIComponent(data.org.slug)}">{s.reference}</a></th>
						<td><span class="chip chip-status-{s.status}">{statusLabels[s.status]}</span></td>
						<td>{formatUtc(s.plannedStart)} → {formatUtc(s.plannedEnd)}</td>
						<td>{formatUtc(s.actualStart)}</td>
						<td>{formatUtc(s.actualEnd)}</td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{/if}

<nav aria-label="Pages" class="pager">
	{#if data.paged}<a href={pageUrl()}>Newest</a>{/if}
	{#if data.nextCursor}<a href={pageUrl(data.nextCursor)}>Older shipments</a>{/if}
</nav>
