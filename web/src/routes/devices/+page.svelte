<script lang="ts">
	import { enhance } from '$app/forms';
	import { calibrationLabels, type Device, type DeviceCredentials, type Registration } from '#lib/devices.ts';
	import type { ActionData, PageData } from './$types';

	let { data, form }: { data: PageData; form: ActionData } = $props();

	// ActionData is a union of every action's result; read it through one shape.
	type Result = {
		action?: 'register' | 'revoke';
		values?: Registration;
		fields?: Record<string, string>;
		message?: string;
		requestId?: string;
		registered?: { device: Device; credentials: DeviceCredentials };
		revoked?: { serial: string };
	};
	const result = $derived((form ?? null) as Result | null);
	const reg = $derived(result?.action === 'register' ? result : null);
	const values = $derived(reg?.values);
	const fields = $derived(reg?.fields ?? {});
	const active = $derived(data.devices.filter((d) => d.status === 'active').length);

	function confirmRevoke(event: SubmitEvent, serial: string) {
		if (!confirm(`Revoke ${serial}? It is disconnected from the broker at once and cannot be re-enabled.`)) {
			event.preventDefault();
		}
	}
</script>

<svelte:head>
	<title>Devices · ColdTrace</title>
</svelte:head>

<h1>Devices</h1>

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

<p>{data.org.name}: {active} active of {data.devices.length} registered.</p>

{#if result?.message}
	<p role="alert" class="status-down">
		{result.message}
		{#if result.requestId}<small>(request {result.requestId})</small>{/if}
	</p>
{/if}
{#if result?.revoked}
	<p role="status" class="status-ok">{result.revoked.serial} was revoked and disconnected from the broker.</p>
{/if}

{#if reg?.registered}
	{@const c = reg.registered.credentials}
	<section class="card credentials" aria-labelledby="creds">
		<h2 id="creds">Credentials for {reg.registered.device.serial}</h2>
		<p><strong>Copy the password now.</strong> It is shown only once; ColdTrace stores only a hash of it.</p>
		<dl>
			<dt>Username and client ID</dt>
			<dd><code>{c.username}</code></dd>
			<dt>Password</dt>
			<dd><code class="secret">{c.password}</code></dd>
			<dt>May publish to</dt>
			<dd>
				<ul>
					{#each c.topics as topic (topic)}
						<li><code>{topic}</code></li>
					{/each}
				</ul>
			</dd>
		</dl>
	</section>
{/if}

{#if data.devices.length === 0}
	<p class="card">No devices registered yet.</p>
{:else}
	<div class="table-wrap">
		<table>
			<caption class="visually-hidden">Registered devices in {data.org.name}</caption>
			<thead>
				<tr>
					<th scope="col">Serial</th>
					<th scope="col">Name</th>
					<th scope="col">Kind</th>
					<th scope="col">Calibration due</th>
					<th scope="col">Status</th>
					{#if data.canWrite}<th scope="col"><span class="visually-hidden">Actions</span></th>{/if}
				</tr>
			</thead>
			<tbody>
				{#each data.devices as d (d.id)}
					<tr class:revoked={d.status === 'revoked'}>
						<th scope="row"><code>{d.serial}</code></th>
						<td>{d.displayName}</td>
						<td>{d.kind}</td>
						<td>
							{d.calibrationDueOn}
							<span class="chip chip-{d.calibration}">{calibrationLabels[d.calibration] ?? d.calibration}</span>
						</td>
						<td>
							{#if d.status === 'revoked'}
								Revoked {d.revokedAt ? d.revokedAt.slice(0, 10) : ''}
							{:else}
								Active
							{/if}
						</td>
						{#if data.canWrite}
							<td>
								{#if d.status === 'active'}
									<form method="POST" action="?/revoke" use:enhance onsubmit={(e) => confirmRevoke(e, d.serial)}>
										<input type="hidden" name="org" value={data.org.slug} />
										<input type="hidden" name="deviceId" value={d.id} />
										<button type="submit" class="danger" aria-label="Revoke {d.serial}">Revoke</button>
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
	<section class="card" aria-labelledby="register">
		<h2 id="register">Register a device</h2>
		<form method="POST" action="?/register" use:enhance novalidate>
			<input type="hidden" name="org" value={data.org.slug} />
			<label>
				Serial
				<input name="serial" required maxlength="64" value={values?.serial ?? ''} aria-invalid={fields.serial ? 'true' : undefined} aria-describedby={fields.serial ? 'serial-error' : undefined} />
				{#if fields.serial}<span id="serial-error" class="field-error">{fields.serial}</span>{/if}
			</label>
			<label>
				Kind
				<select name="kind" value={values?.kind ?? 'sensor'} aria-invalid={fields.kind ? 'true' : undefined}>
					<option value="sensor">Sensor</option>
					<option value="gateway">Gateway</option>
				</select>
				{#if fields.kind}<span class="field-error">{fields.kind}</span>{/if}
			</label>
			<label>
				Name
				<input name="displayName" required maxlength="120" value={values?.displayName ?? ''} aria-invalid={fields.displayName ? 'true' : undefined} aria-describedby={fields.displayName ? 'name-error' : undefined} />
				{#if fields.displayName}<span id="name-error" class="field-error">{fields.displayName}</span>{/if}
			</label>
			<label>
				Calibration due
				<input name="calibrationDueOn" type="date" required value={values?.calibrationDueOn ?? ''} aria-invalid={fields.calibrationDueOn ? 'true' : undefined} aria-describedby={fields.calibrationDueOn ? 'cal-error' : undefined} />
				{#if fields.calibrationDueOn}<span id="cal-error" class="field-error">{fields.calibrationDueOn}</span>{/if}
			</label>
			<button type="submit">Register</button>
		</form>
	</section>
{/if}
