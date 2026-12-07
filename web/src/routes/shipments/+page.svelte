<script lang="ts">
	import { formatUtc, shipmentStatuses, statusLabels } from '#lib/shipments.ts';
	import type { PageData } from './$types';

	let { data }: { data: PageData } = $props();

	const pageUrl = (params: Record<string, string>) => {
		const q = new URLSearchParams({ org: data.org.slug, ...params });
		return `/shipments?${q}`;
	};
</script>

<svelte:head>
	<title>Shipments · ColdTrace</title>
</svelte:head>

<h1>Shipments</h1>

<form method="GET" class="org-picker">
	{#if data.orgs.length > 1}
		<label>
			Organization
			<select name="org" value={data.org.slug}>
				{#each data.orgs as o (o.slug)}
					<option value={o.slug}>{o.name}</option>
				{/each}
			</select>
		</label>
	{:else}
		<input type="hidden" name="org" value={data.org.slug} />
	{/if}
	<label>
		Status
		<select name="status" value={data.status}>
			<option value="">All</option>
			{#each shipmentStatuses as s (s)}
				<option value={s}>{statusLabels[s]}</option>
			{/each}
		</select>
	</label>
	<button type="submit">Show</button>
</form>

{#if data.shipments.length === 0}
	<p class="card">{data.status ? `No ${statusLabels[data.status].toLowerCase()} shipments.` : 'No shipments yet.'}</p>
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
	{#if data.paged}<a href={pageUrl(data.status ? { status: data.status } : {})}>Newest</a>{/if}
	{#if data.nextCursor}<a href={pageUrl({ ...(data.status ? { status: data.status } : {}), cursor: data.nextCursor })}>Older shipments</a>{/if}
</nav>
