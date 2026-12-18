<script lang="ts">
  import { onMount, untrack } from 'svelte'
  import { api, type SecretCandidates } from './api'
  import { catalog, loadSecrets } from './catalog.svelte'

  // Rewrites a .container file so values come from Podman secrets. Secrets are created
  // right away; the file change is handed back to the editor and still has to be saved.
  let {
    path,
    content,
    onclose,
    onapply,
  }: {
    path: string
    content: string
    onclose: () => void
    // moved: a value that was in the file is now a secret, but still in the file's history
    onapply: (content: string, notice: string, moved?: boolean) => void
  } = $props()

  let dialog: HTMLDialogElement
  let error = $state('')
  let busy = $state(false)
  // A snapshot of the file when the dialog opened; the server finds the candidates and
  // rewrites the lines (quadlet.go), the same as for the terminal UI
  const snapshot = untrack(() => content)
  let envs = $state<SecretCandidates['envs']>([])
  let binds = $state<SecretCandidates['binds']>([])

  let name = $state<Record<string, string>>({})
  let existing = $state('')
  let refType = $state<'env' | 'mount'>('env')
  let refTarget = $state('')

  onMount(() => {
    loadSecrets()
    dialog.showModal()
    api
      .secretCandidates(untrack(() => path), snapshot)
      .then((c) => ((envs = c.envs), (binds = c.binds)))
      .catch((e) => (error = e.message))
  })

  async function exists(n: string) {
    await loadSecrets()
    return catalog.secrets.some((s) => s.name === n && s.exists)
  }

  async function run(fn: () => Promise<void>) {
    busy = true
    error = ''
    try {
      await fn()
    } catch (e: any) {
      error = e.message
    } finally {
      busy = false
    }
  }

  const moveEnv = (e: (typeof envs)[number]) =>
    run(async () => {
      const n = name['e' + e.line] || e.suggested
      if ((await exists(n)) && !confirm(`Replace the value of the existing secret "${n}"?`)) return
      const { content: next } = await api.secretRef(snapshot, e.line, n, 'env', e.key)
      await api.setSecret({ name: n, value: e.value, replace: true })
      onapply(next, `Created secret "${n}" and replaced Environment=${e.key}. Save to apply.`, true)
    })

  const moveFile = (b: (typeof binds)[number]) =>
    run(async () => {
      const n = name['b' + b.line] || b.suggested
      if ((await exists(n)) && !confirm(`Replace the value of the existing secret "${n}"?`)) return
      const { content: next } = await api.secretRef(snapshot, b.line, n, 'mount', b.target)
      await api.setSecret({ name: n, fromFile: b.source, replace: true })
      onapply(next, `Created secret "${n}" from ${b.source}. It is mounted read-only at ${b.target}; add uid=, gid= or mode= if the app needs them. Save to apply.`)
    })

  const addRef = () =>
    run(async () => {
      if (!existing) return
      const { content: next } = await api.secretRef(snapshot, -1, existing, refType, refTarget.trim())
      onapply(next, `Added a reference to "${existing}". Save to apply.`)
    })
</script>

<dialog class="wide" bind:this={dialog} onclose={onclose}>
  <h2>Secrets for <code>{path}</code></h2>
  <p class="muted">
    Values move into Podman's secret store and are never shown again. Secrets are created immediately; the file change
    lands in the editor for you to review and save.
  </p>

  <h3>Environment variables</h3>
  {#each envs as e (e.line)}
    <div class="row line">
      <code class="grow">{e.key}={e.masked}</code>
      <input placeholder={e.suggested} bind:value={name['e' + e.line]} />
      <button disabled={busy} onclick={() => moveEnv(e)}>Move to secret</button>
    </div>
  {:else}
    <p class="muted small">No single-value <code>Environment=</code> lines.</p>
  {/each}

  <h3>Mounted files</h3>
  {#each binds as b (b.line)}
    <div class="row line">
      <code class="grow">{b.source} → {b.target}</code>
      <input placeholder={b.suggested} bind:value={name['b' + b.line]} />
      <button disabled={busy} onclick={() => moveFile(b)} title="Only for single files such as keys or certificates">Move to secret</button>
    </div>
  {:else}
    <p class="muted small">No bind mounts.</p>
  {/each}
  {#if binds.length}<p class="muted small">Only use this for single files such as keys; directories cannot become secrets.</p>{/if}

  <h3>Use an existing secret</h3>
  <div class="row wrap">
    <select bind:value={existing}>
      <option value="">Choose a secret</option>
      {#each catalog.secrets.filter((s) => s.exists) as s}<option value={s.name}>{s.name}</option>{/each}
    </select>
    <select bind:value={refType}>
      <option value="env">as environment variable</option>
      <option value="mount">as file</option>
    </select>
    <input class="grow" placeholder={refType === 'env' ? 'VARIABLE (default: secret name)' : '/run/secrets/<name>'} bind:value={refTarget} />
    <button disabled={!existing || busy} onclick={addRef}>Insert</button>
  </div>

  {#if error}<div class="error-box">{error}</div>{/if}
  <div class="row foot">
    <span class="grow"></span>
    <button onclick={() => dialog.close()}>Close</button>
  </div>
</dialog>

<style>
  h3 {
    margin: 16px 0 8px;
    font-size: 14px;
  }
  .line {
    margin-bottom: 6px;
  }
  .line code {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .small {
    font-size: 12.5px;
  }
  .foot {
    margin-top: 16px;
  }
</style>
