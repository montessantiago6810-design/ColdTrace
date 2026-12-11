<script lang="ts">
	import { shortHash } from '#lib/cases.ts';
	import { formatUtc } from '#lib/shipments.ts';
	import type { PageData } from './$types';

	let { data }: { data: PageData } = $props();
	const orgQ = $derived(`org=${encodeURIComponent(data.org.slug)}`);
</script>

<svelte:head>
	<title>Cases · ColdTrace</title>
</svelte:head>

<h1>Case files</h1>
<p>
	A case freezes a shipment's evidence (readings, rule evaluation, alerts and profile limits) at the moment it was opened. Open one from a
	shipment page.
</p>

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

{#if data.cases.length === 0}
	<p class="card">No cases yet.</p>
{:else}
	<div class="table-wrap">
		<table>
			<caption class="visually-hidden">Cases in {data.org.name}, newest first</caption>
			<thead>
				<tr>
					<th scope="col">Case</th>
					<th scope="col">Title</th>
					<th scope="col">Shipment</th>
					<th scope="col">Opened</th>
					<th scope="col">Readings</th>
					<th scope="col">Snapshot SHA-256</th>
				</tr>
			</thead>
			<tbody>
				{#each data.cases as c (c.id)}
					<tr>
						<th scope="row"><a href="/cases/{c.id}?{orgQ}">{c.reference}</a></th>
						<td>{c.title}</td>
						<td>{c.shipmentReference}</td>
						<td>{formatUtc(c.createdAt)} by {c.createdByName}</td>
						<td>{c.readings}</td>
						<td><code title={c.snapshotSha256}>{shortHash(c.snapshotSha256)}</code></td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{/if}
