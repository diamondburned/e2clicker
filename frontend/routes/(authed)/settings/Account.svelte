<script lang="ts">
  import Icon from "#lib/components/Icon.svelte";
  import Dialog from "#lib/components/Dialog.svelte";
  import QRCode from "#lib/components/QRCode.svelte";
  import ErrorBox from "#lib/components/ErrorBox.svelte";
  import PreferenceItem from "#lib/components/preference/PreferenceItem.svelte";
  import PreferenceGroup from "#lib/components/preference/PreferenceGroup.svelte";

  import { goto } from "$app/navigation";
  import * as api from "#lib/api.svelte.ts";
  import { user } from "#lib/api.svelte.ts";
  import { exportDoseHistory } from "#lib/export.ts";
  import { addToast } from "#lib/toasts.ts";
  import { onMount, tick } from "svelte";
  import { fade } from "svelte/transition";

  onMount(async () => {
    await api.updateUser();
  });

  let showSecretDialog = $state(false);
  let showDeleteDialog = $state(false);
  let deleteStep = $state<"confirm" | "exporting" | "deleting">("confirm");
  let deleteError = $state<unknown>(null);

  function prettySecret(secret: string) {
    return secret.replace(/(.{4})/g, "$1 ").trim();
  }

  function openDeleteDialog() {
    deleteStep = "confirm";
    deleteError = null;
    showDeleteDialog = true;
  }

  async function performAccountDeletion() {
    if (deleteStep !== "confirm") {
      return;
    }

    deleteError = null;
    try {
      deleteStep = "exporting";
      await tick();
      await exportDoseHistory("text/csv", "e2clicker");

      deleteStep = "deleting";
      await tick();
      await api.deleteAccount();

      showDeleteDialog = false;
      addToast({ message: "Your account has been deleted." });
      await goto("/");
    } catch (err) {
      deleteError = err;
      deleteStep = "confirm";
    }
  }
</script>

<PreferenceGroup name="Account">
  {#snippet description()}
    Change your account settings.
  {/snippet}

  <PreferenceItem name="Name">
    {#snippet description()}
      Your name as it appears on the site.
    {/snippet}
    <input type="text" autocomplete="off" value={$user?.name ?? ""} disabled />
  </PreferenceItem>

  <PreferenceItem name="Secret">
    {#snippet description()}
      Your account secret. This is used to identify your account apart from others. It can not be
      changed.
      <b>It is strongly recommended that you store this in a safe place.</b>
    {/snippet}
    <button onclick={() => (showSecretDialog = true)} disabled={$user == null}>
      Reveal Secret <Icon name="visibility" />
    </button>
  </PreferenceItem>

  <PreferenceItem name="Delete Account">
    {#snippet description()}
      Permanently delete your account and all associated data. Before deletion begins, your dosage
      history will be automatically exported as a CSV file.
    {/snippet}
    <button class="outline danger" onclick={openDeleteDialog} disabled={$user == null}>
      Delete Account <Icon name="delete-forever" />
    </button>
  </PreferenceItem>
</PreferenceGroup>

{#if $user}
  <Dialog bind:open={showSecretDialog} class="account-qr max-w-[400px]" dismissible>
    <header>
      <h3 class="text-center">Your Account Secret</h3>
    </header>

    <section class="flex flex-col items-center spaced m-0" transition:fade={{ duration: 200 }}>
      <QRCode class="max-w-56" content={api.secretQRData($user.secret)} padding={2} />
      <p class="secret font-mono">{prettySecret($user.secret)}</p>
    </section>
  </Dialog>

  <Dialog
    bind:open={showDeleteDialog}
    class="account-delete max-w-[460px]"
    dismissible={deleteStep === "confirm"}
  >
    <header>
      <h3>{deleteStep === "confirm" ? "Delete Your Account?" : "Deleting Account"}</h3>
    </header>

    {#if deleteStep === "confirm"}
      <div class="spaced m-0">
        <p>
          This will permanently delete your account, dosage schedule, dosage history, sessions, and
          notification preferences. <b>This cannot be undone.</b>
        </p>
        <p class="muted m-0">
          Your full dosage history will be automatically downloaded as a CSV file before deletion
          begins.
        </p>
        <ErrorBox error={deleteError} prefix="cannot delete account" />
      </div>

      <footer class="mt-4 flex flex-wrap items-center justify-end gap-2">
        <button
          type="button"
          class="outline"
          onclick={() => (showDeleteDialog = false)}
        >
          Cancel <Icon name="close" />
        </button>
        <button type="button" class="danger" onclick={performAccountDeletion}>
          Delete Forever <Icon name="delete-forever" />
        </button>
      </footer>
    {:else}
      <div class="delete-status flex items-center gap-3 m-0" role="status" aria-live="polite">
        <span aria-busy="true"></span>
        <span>
          {deleteStep === "exporting"
            ? "Exporting your dosage history..."
            : "Deleting your account forever..."}
        </span>
      </div>
    {/if}
  </Dialog>
{/if}

<style lang="scss">
  button.danger {
    --pico-background-color: var(--pico-del-color);
    --pico-border-color: var(--pico-del-color);
    --pico-color: var(--pico-background-color);

    &:hover {
      --pico-background-color: color-mix(in srgb, var(--pico-del-color), black 15%);
      --pico-border-color: color-mix(in srgb, var(--pico-del-color), black 15%);
    }

    &.outline {
      --pico-background-color: transparent;
      --pico-border-color: var(--pico-del-color);
      --pico-color: var(--pico-del-color);
      --button-background: var(--pico-del-color);

      &:hover {
        --pico-background-color: var(--pico-button-outline-hover-background);
      }
    }
  }
</style>
