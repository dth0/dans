import { useEffect, useRef, useState, type ReactNode } from "react";
import Alert from "@cloudscape-design/components/alert";
import Button from "@cloudscape-design/components/button";
import Container from "@cloudscape-design/components/container";
import Header from "@cloudscape-design/components/header";
import FormField from "@cloudscape-design/components/form-field";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Modal from "@cloudscape-design/components/modal";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import {
  APIError,
  createTSIGKey,
  deleteTSIGKey,
  detachZoneTransferKey,
  attachZoneTransferKey,
  getTSIGKeyDrift,
  getTSIGKeyUsage,
  getTSIGMode,
  getZoneTransferKeyDrift,
  listZoneTransferKeys,
  putTSIGKeyDescription,
  resyncTSIGKeys,
  resyncZoneTransferKeys,
  revealTSIGKey,
  rotateTSIGKey,
  switchTSIGMode,
  tsigKeysPath,
  type ManagedTSIGKey,
  type TSIGAlgorithm,
  type TSIGDeleteFailure,
  type TSIGDriftItem,
  type TSIGKeyZone,
  type TSIGMode,
  type TSIGResyncResult,
  type TSIGSecret,
  type ZoneTransferKeyList,
  type ZoneTransferKey,
} from "./api.ts";
import { Choice, Failure, Field } from "./controls.tsx";
import {
  ConfirmAction,
  RemoteSearchSelector,
  managementError,
  queryPath,
  usePage,
} from "./management-controls.tsx";

const statuses = { managed: "Managed", unmanaged: "Unmanaged" };
const transferStatuses = {
  managed: "Managed",
  unmanaged: "Unmanaged",
  missing_upstream: "Missing upstream",
};
const driftStatuses = {
  missing_upstream: "Missing upstream",
  algorithm_mismatch: "Algorithm mismatch",
  secret_mismatch: "Secret mismatch",
  unmanaged: "Unmanaged",
};
const transferWarning =
  "Changes made directly in PowerDNS bypass DANS and appear as drift. DANS reports only the observed result and never retries or resyncs automatically.";
const incomplete =
  "The API confirmed success but its result was incomplete. Read the current state before another write. This request was not retried.";
const gateRefusal =
  "The deployment configuration does not allow enabling feature modes such as managed TSIG mode. A platform operator must set feature_mode_allowed on every DANS instance.";

// Unmounting a dialog discards all its state, including secret fields. Late
// responses cannot reopen a closed dialog or carry secrets to another page.
function Dialog({
  title,
  children,
  close,
  footer,
  busy = false,
}: {
  title: string;
  children: ReactNode;
  close: () => void;
  footer?: ReactNode;
  busy?: boolean;
}) {
  return (
    <Modal
      visible
      size="large"
      header={title}
      closeAriaLabel={"Close " + title.toLowerCase()}
      onDismiss={() => {
        if (!busy) close();
      }}
      footer={footer}
    >
      <SpaceBetween size="m">{children}</SpaceBetween>
    </Modal>
  );
}

function SecretView({
  value,
  close,
  warning,
}: {
  value: TSIGSecret;
  close: () => void;
  warning?: string;
}) {
  const [copyError, setCopyError] = useState("");
  return (
    <Dialog
      title="TSIG secret"
      close={close}
      footer={<Button onClick={close}>Done</Button>}
    >
      <Alert type="warning">
        Copy this secret now. Closing this view or navigating away clears it. A
        later reveal requires explicit audited confirmation.
      </Alert>
      {warning && <Alert type="warning">{warning}</Alert>}
      <p>
        {value.name} · {value.algorithm}
      </p>
      <div aria-label="TSIG secret value">
        <code>{value.secret}</code>
      </div>
      <Button
        onClick={async () => {
          try {
            await navigator.clipboard.writeText(value.secret);
            setCopyError("");
          } catch {
            setCopyError(
              "Could not copy. Select the displayed secret and copy it manually.",
            );
          }
        }}
      >
        Copy secret
      </Button>
      <Failure error={copyError} />
    </Dialog>
  );
}

function SecretSource({
  mode,
  setMode,
  secret,
  setSecret,
  disabled,
}: {
  mode: string;
  setMode: (value: string) => void;
  secret: string;
  setSecret: (value: string) => void;
  disabled: boolean;
}) {
  return (
    <>
      <Choice
        label="Secret source"
        value={mode}
        onChange={(v) => {
          setMode(v);
          setSecret("");
        }}
        options={[
          { value: "generated", label: "Generate secret" },
          { value: "supplied", label: "Supply Base64 secret" },
        ]}
      />
      {mode === "supplied" && (
        <FormField label="Base64 secret">
          <Input
            type="password"
            autoComplete="off"
            value={secret}
            onChange={({ detail }) => setSecret(detail.value)}
            disabled={disabled}
          />
        </FormField>
      )}
    </>
  );
}

function CreateKey({
  close,
  reload,
}: {
  close: () => void;
  reload: () => void;
}) {
  const [name, setName] = useState(""),
    [description, setDescription] = useState(""),
    [algorithm, setAlgorithm] = useState<TSIGAlgorithm>("hmac-sha256"),
    [mode, setMode] = useState("generated"),
    [secret, setSecret] = useState(""),
    [created, setCreated] = useState<TSIGSecret | null>(null),
    [busy, setBusy] = useState(false),
    [error, setError] = useState(""),
    [blocked, setBlocked] = useState(false);
  const pending = useRef(false);
  if (created) return <SecretView value={created} close={close} />;
  async function save() {
    if (pending.current || blocked) return;
    if (
      !name.trim() ||
      description.length < 1 ||
      [...description].length > 1024 ||
      (mode === "supplied" && !secret)
    ) {
      setError(
        "Enter a key name, a description of 1–1024 characters, and a Base64 secret when supplying one.",
      );
      return;
    }
    pending.current = true;
    setBusy(true);
    setError("");
    const supplied = secret;
    setSecret("");
    try {
      const result = await createTSIGKey({
        name,
        description,
        algorithm,
        ...(mode === "supplied" ? { secret: supplied } : {}),
      });
      reload();
      if (!result?.secret) {
        setError(incomplete);
        setBlocked(true);
      } else setCreated(result);
    } catch (error) {
      setError(managementError(error));
      if (error instanceof APIError && error.uncertain) setBlocked(true);
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return (
    <Dialog
      title="Create TSIG key"
      close={close}
      busy={busy}
      footer={
        <SpaceBetween direction="horizontal" size="xs">
          <Button disabled={busy} onClick={close}>
            Cancel
          </Button>
          <Button
            variant="primary"
            loading={busy}
            disabled={blocked}
            onClick={save}
          >
            Create key
          </Button>
        </SpaceBetween>
      }
    >
      <Failure error={error} />
      <Field
        label="Key name"
        value={name}
        onChange={setName}
        disabled={busy || blocked}
      />
      <Field
        label="Description"
        value={description}
        onChange={setDescription}
        disabled={busy || blocked}
      />
      <Choice
        label="Algorithm"
        value={algorithm}
        onChange={(v) => setAlgorithm(v as TSIGAlgorithm)}
        options={["hmac-sha256", "hmac-sha384", "hmac-sha512"].map((value) => ({
          value,
          label: value,
        }))}
      />
      <SecretSource
        mode={mode}
        setMode={setMode}
        secret={secret}
        setSecret={setSecret}
        disabled={busy || blocked}
      />
    </Dialog>
  );
}

function DescribeKey({
  item,
  close,
  reload,
}: {
  item: ManagedTSIGKey;
  close: () => void;
  reload: () => void;
}) {
  const [description, setDescription] = useState(item.description || ""),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [blocked, setBlocked] = useState(false);
  const pending = useRef(false);
  return (
    <Dialog
      title="Edit description"
      close={close}
      busy={busy}
      footer={
        <SpaceBetween direction="horizontal" size="xs">
          <Button disabled={busy} onClick={close}>
            Cancel
          </Button>
          <Button
            variant="primary"
            loading={busy}
            disabled={blocked}
            onClick={async () => {
              if (pending.current || blocked) return;
              if (![...description].length || [...description].length > 1024) {
                setError("Description must be 1–1024 characters.");
                return;
              }
              pending.current = true;
              setBusy(true);
              try {
                await putTSIGKeyDescription(item.id, description);
                reload();
                close();
              } catch (error) {
                setError(managementError(error));
                if (error instanceof APIError && error.uncertain)
                  setBlocked(true);
              } finally {
                pending.current = false;
                setBusy(false);
              }
            }}
          >
            Save description
          </Button>
        </SpaceBetween>
      }
    >
      <p>{item.name}</p>
      <Field
        label="Description"
        value={description}
        onChange={setDescription}
        disabled={busy || blocked}
      />
      <Failure error={error} />
    </Dialog>
  );
}

function RotateKey({
  item,
  close,
  reload,
}: {
  item: ManagedTSIGKey;
  close: () => void;
  reload: () => void;
}) {
  const [mode, setMode] = useState("generated"),
    [secret, setSecret] = useState(""),
    [rotated, setRotated] = useState<TSIGSecret | null>(null),
    [busy, setBusy] = useState(false),
    [attempted, setAttempted] = useState(false),
    [error, setError] = useState("");
  const pending = useRef(false);
  if (rotated) return <SecretView value={rotated} close={close} />;
  async function rotate() {
    if (pending.current || attempted) return;
    if (mode === "supplied" && !secret) {
      setError("Enter a Base64 secret or choose to generate one.");
      return;
    }
    pending.current = true;
    setAttempted(true);
    setBusy(true);
    setError("");
    const supplied = secret;
    setSecret("");
    try {
      const result = await rotateTSIGKey(
        item.id,
        mode === "supplied" ? supplied : undefined,
      );
      reload();
      if (!result?.secret) setError(incomplete);
      else setRotated(result);
    } catch (error) {
      setError(managementError(error));
      if (error instanceof APIError && error.uncertain) reload();
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return (
    <Dialog
      title="Rotate TSIG secret"
      close={close}
      busy={busy}
      footer={
        <SpaceBetween direction="horizontal" size="xs">
          <Button disabled={busy} onClick={close}>
            Cancel
          </Button>
          <Button
            variant="primary"
            loading={busy}
            disabled={attempted}
            onClick={rotate}
          >
            Rotate secret
          </Button>
        </SpaceBetween>
      }
    >
      <Alert type="warning">
        Rotate the secret of {item.name}? Secondaries using this key lose
        transfer access until they receive the new secret. The new secret is
        shown once. The request is sent once and never retried.
      </Alert>
      <Failure error={error} />
      <SecretSource
        mode={mode}
        setMode={setMode}
        secret={secret}
        setSecret={setSecret}
        disabled={busy || attempted}
      />
    </Dialog>
  );
}

function Usage({ item, close }: { item: ManagedTSIGKey; close: () => void }) {
  const [zones, setZones] = useState<TSIGKeyZone[] | null>(null),
    [error, setError] = useState("");
  useEffect(() => {
    let active = true;
    getTSIGKeyUsage(item.id)
      .then((result) => {
        if (active) setZones(result.zones);
      })
      .catch((error) => {
        if (active) setError(managementError(error));
      });
    return () => {
      active = false;
    };
  }, [item.id]);
  return (
    <Dialog
      title="Key usage"
      close={close}
      footer={<Button onClick={close}>Done</Button>}
    >
      <p>
        Live reference scan for {item.name}. An incomplete scan is not an
        unreferenced result.
      </p>
      <Failure error={error} />
      {zones === null && !error ? (
        <p role="status">Scanning zones…</p>
      ) : (
        zones && <ZoneReferences zones={zones} />
      )}
    </Dialog>
  );
}
function ZoneReferences({
  zones,
  label,
}: {
  zones: TSIGKeyZone[];
  label?: string;
}) {
  return zones.length ? (
    <ul aria-label={label}>
      {zones.map((zone) => (
        <li key={zone.id}>
          <Link href={"#/zones/" + encodeURIComponent(zone.id)}>
            {zone.name}
          </Link>
        </li>
      ))}
    </ul>
  ) : (
    <p>No referencing zones observed.</p>
  );
}

function isDeleteFailure(body: unknown): body is TSIGDeleteFailure {
  return (
    !!body &&
    Array.isArray((body as TSIGDeleteFailure).detached) &&
    Array.isArray((body as TSIGDeleteFailure).failed)
  );
}

function DeleteKey({
  item,
  close,
  reload,
}: {
  item: ManagedTSIGKey;
  close: () => void;
  reload: () => void;
}) {
  const [zones, setZones] = useState<TSIGKeyZone[] | null>(null),
    [scanError, setScanError] = useState(""),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [attempted, setAttempted] = useState(false),
    // detached is null when the API confirmed the deletion without a readable
    // list of detached zones.
    [deleted, setDeleted] = useState<{ detached: TSIGKeyZone[] | null } | null>(
      null,
    ),
    [progress, setProgress] = useState<TSIGDeleteFailure | null>(null),
    [failure, setFailure] = useState<"" | "unknown" | "refused" | "gone">(
      "",
    );
  const pending = useRef(false);
  useEffect(() => {
    let active = true;
    getTSIGKeyUsage(item.id)
      .then((result) => {
        if (active) setZones(result.zones);
      })
      .catch((error) => {
        if (active) setScanError(managementError(error));
      });
    return () => {
      active = false;
    };
  }, [item.id]);
  async function remove() {
    if (pending.current || attempted) return;
    pending.current = true;
    setAttempted(true);
    setBusy(true);
    setError("");
    try {
      const result = await deleteTSIGKey(item.id);
      reload();
      setDeleted({
        detached: Array.isArray(result?.detached) ? result.detached : null,
      });
    } catch (error) {
      setError(managementError(error));
      const unknown = error instanceof APIError && error.uncertain;
      if (error instanceof APIError && isDeleteFailure(error.body))
        setProgress(error.body);
      setFailure(
        unknown
          ? "unknown"
          : error instanceof APIError && error.status === 404
            ? "gone"
            : "refused",
      );
      reload();
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return (
    <Dialog
      title="Delete TSIG key"
      close={close}
      busy={busy}
      footer={
        <SpaceBetween direction="horizontal" size="xs">
          <Button disabled={busy} onClick={close}>
            Done
          </Button>
          {!deleted && (
            <Button
              variant="primary"
              disabled={attempted || zones === null}
              loading={busy}
              onClick={remove}
            >
              Confirm delete key
            </Button>
          )}
        </SpaceBetween>
      }
    >
      {deleted ? (
        <>
          <Alert type="success">{item.name} was deleted.</Alert>
          <Header variant="h2">Detached zones</Header>
          {deleted.detached ? (
            <ZoneReferences zones={deleted.detached} label="Detached zones" />
          ) : (
            <Alert type="warning">
              The API confirmed the deletion, but its list of detached zones
              was incomplete. Check the transfer keys of the zones that listed
              this key.
            </Alert>
          )}
        </>
      ) : (
        <>
          <Alert type="warning">
            Delete {item.name}? DANS first detaches it from every zone listed
            below, one audited write per zone, then deletes the key. Secondaries
            using this key lose transfer access. The first failure stops the
            deletion, and nothing is retried.
          </Alert>
          <Failure error={scanError} />
          {zones === null && !scanError && (
            <p role="status">Scanning zones…</p>
          )}
          {zones && (
            <>
              <Header variant="h2">Zones to detach</Header>
              <ZoneReferences zones={zones} label="Zones to detach" />
              <p>The server scans the zones again when you confirm.</p>
            </>
          )}
          <Failure error={error} />
          {progress && (
            <>
              <Header variant="h2">Detached before the failure</Header>
              {progress.detached.length ? (
                <ZoneReferences zones={progress.detached} label="Detached zones" />
              ) : (
                <p>No zone was detached.</p>
              )}
              {progress.failed.length > 0 && (
                <>
                  <Header variant="h2">Failed</Header>
                  <ZoneReferences zones={progress.failed} label="Failed zones" />
                </>
              )}
            </>
          )}
          {failure === "gone" && (
            <Alert type="error">
              The key no longer exists. Another change may have deleted it;
              the key list was reloaded.
            </Alert>
          )}
          {failure && failure !== "gone" && (
            <Alert type="error">
              {failure === "refused"
                ? "The key still exists."
                : progress?.failed.length
                  ? "The key still exists. Whether the failed zone was detached is unknown."
                  : "The outcome of the key deletion is unknown. The key may or may not have been deleted."}{" "}
              This view offers no further delete. Inspect live state and start a
              new action; repeating the delete continues from the remaining
              zones.
            </Alert>
          )}
        </>
      )}
    </Dialog>
  );
}

function driftSubject(item: TSIGDriftItem) {
  return item.kind === "key"
    ? "Key " + (item.key_name ?? item.key_id ?? "")
    : (item.value ?? item.key_name ?? "") + " on " + (item.zone_name ?? "");
}

function DriftItems({ items, label }: { items: TSIGDriftItem[]; label: string }) {
  return (
    <ul aria-label={label}>
      {items.map((item, index) => (
        <li key={index}>
          {driftSubject(item)}: {driftStatuses[item.status]}
        </li>
      ))}
    </ul>
  );
}

function isResyncResult(body: unknown): body is TSIGResyncResult {
  return (
    !!body &&
    Array.isArray((body as TSIGResyncResult).applied) &&
    Array.isArray((body as TSIGResyncResult).failed)
  );
}

// Drift is read only on request: a full report reads every managed key and
// attached zone from PowerDNS.
function DriftPanel({
  zoneId,
  resynced,
}: {
  zoneId?: string;
  resynced?: () => void;
}) {
  const [items, setItems] = useState<TSIGDriftItem[] | null>(null),
    [loading, setLoading] = useState(false),
    [error, setError] = useState(""),
    [confirm, setConfirm] = useState(false),
    [result, setResult] = useState<{
      value: TSIGResyncResult;
      error: string;
      unknown: boolean;
    } | null>(null);
  // Each drift read and each finished resync takes a new generation, so a
  // read answered after a newer read or a resync cannot replace newer state.
  const generation = useRef(0);
  async function check() {
    const current = ++generation.current;
    setLoading(true);
    setError("");
    try {
      const report = await (zoneId
        ? getZoneTransferKeyDrift(zoneId)
        : getTSIGKeyDrift());
      if (current === generation.current) setItems(report.items);
    } catch (error) {
      if (current !== generation.current) return;
      setItems(null);
      setError(managementError(error));
    } finally {
      if (current === generation.current) setLoading(false);
    }
  }
  const differences = items?.filter((item) => item.status !== "unmanaged");
  const scope = zoneId ? "this zone" : "all keys";
  return (
    <Container
      header={
        <Header
          variant="h2"
          description={
            "Compares the keys and attachments DANS manages for " +
            scope +
            " with live PowerDNS. Secrets are compared but never shown."
          }
          actions={
            <SpaceBetween direction="horizontal" size="xs">
              <Button onClick={check} loading={loading}>
                Check drift
              </Button>
              <Button onClick={() => setConfirm(true)}>
                {zoneId ? "Resync zone" : "Resync all keys"}
              </Button>
            </SpaceBetween>
          }
        >
          Drift
        </Header>
      }
    >
      <SpaceBetween size="m">
        {error && (
          <Alert type="error">
            Drift is unknown. The drift read did not complete, so this is not a
            clean result. {error}
          </Alert>
        )}
        {!items && !error && !loading && <p>Drift has not been checked.</p>}
        {items && differences && (
          <>
            {differences.length ? (
              <DriftItems items={differences} label="Managed differences" />
            ) : (
              <p>No managed differences. DANS and PowerDNS agree.</p>
            )}
            {items.length > differences.length && (
              <>
                <p>
                  Unmanaged keys and values exist only in PowerDNS. Resync never
                  changes them.
                </p>
                <DriftItems
                  items={items.filter((item) => item.status === "unmanaged")}
                  label="Unmanaged items"
                />
              </>
            )}
          </>
        )}
        {result && (
          <Alert
            type={result.error ? "error" : "success"}
            header={result.error ? "Resync stopped" : "Resync finished"}
          >
            {result.value.applied.length ? (
              <DriftItems items={result.value.applied} label="Applied" />
            ) : (
              <p>Nothing was applied.</p>
            )}
            {result.value.failed.length > 0 && (
              <DriftItems items={result.value.failed} label="Failed" />
            )}
            {result.error && (
              <p>
                {result.unknown
                  ? "The outcome of the failed step is unknown. "
                  : ""}
                {result.value.error || result.error} Nothing was retried. Check
                drift before another resync.
              </p>
            )}
          </Alert>
        )}
      </SpaceBetween>
      {confirm && (
        <ConfirmAction
          singleAttempt
          size="large"
          title={zoneId ? "Resync zone" : "Resync all keys"}
          close={() => setConfirm(false)}
          action={async () => {
            try {
              const value = await (zoneId
                ? resyncZoneTransferKeys(zoneId)
                : resyncTSIGKeys());
              if (!isResyncResult(value))
                throw new APIError(incomplete, 200, true);
              setResult({ value, error: "", unknown: false });
            } catch (error) {
              if (!(error instanceof APIError && isResyncResult(error.body)))
                throw error;
              setResult({
                value: error.body,
                error: managementError(error),
                unknown: error.uncertain,
              });
            }
            generation.current++;
            setConfirm(false);
            setItems(null);
            setError("");
            setLoading(false);
            resynced?.();
          }}
        >
          Push every managed difference for {scope} to PowerDNS, one audited
          request each? Unmanaged keys and values are not changed. The first
          failure stops the resync, and nothing is retried.
        </ConfirmAction>
      )}
    </Container>
  );
}

export function useTSIGMode() {
  const [mode, setMode] = useState<TSIGMode | null>(null),
    [error, setError] = useState(""),
    [revision, setRevision] = useState(0);
  useEffect(() => {
    let active = true;
    setError("");
    getTSIGMode()
      .then((value) => {
        if (active) setMode(value);
      })
      .catch((error) => {
        if (active) setError(managementError(error));
      });
    return () => {
      active = false;
    };
  }, [revision]);
  return { mode, setMode, error, reload: () => setRevision((r) => r + 1) };
}

function isTSIGMode(body: unknown): body is TSIGMode {
  const mode = body as TSIGMode;
  return (
    !!body &&
    (mode.mode === "on" || mode.mode === "off") &&
    typeof mode.epoch === "number" &&
    typeof mode.enable_allowed === "boolean"
  );
}

function ModePanel({
  mode,
  update,
  reload,
}: {
  mode: TSIGMode;
  update: (mode: TSIGMode) => void;
  reload: () => void;
}) {
  const [confirm, setConfirm] = useState(false);
  const on = mode.mode === "on";
  return (
    <Container
      header={
        <Header
          variant="h2"
          actions={
            <Button onClick={() => setConfirm(true)}>
              {on ? "Disable managed TSIG mode" : "Enable managed TSIG mode"}
            </Button>
          }
        >
          Managed TSIG mode
        </Header>
      }
    >
      <SpaceBetween size="s">
        <p aria-label="Managed TSIG mode state">
          Managed TSIG mode is {on ? "on" : "off"} · epoch {mode.epoch}
          {mode.changed_at
            ? ` · changed ${mode.changed_at} by ${mode.changed_by || "—"}`
            : ""}
        </p>
        {!on && !mode.enable_allowed && (
          <Alert type="info">
            This instance's configuration does not allow enabling feature modes
            such as managed TSIG mode (feature_mode_allowed).
          </Alert>
        )}
      </SpaceBetween>
      {confirm && (
        <ConfirmAction
          singleAttempt
          size="large"
          title={on ? "Disable managed TSIG mode" : "Enable managed TSIG mode"}
          close={() => setConfirm(false)}
          action={async () => {
            try {
              const value = await switchTSIGMode(!on);
              if (!isTSIGMode(value)) {
                reload();
                throw new APIError(incomplete, 200, true);
              }
              update(value);
              setConfirm(false);
            } catch (error) {
              if (error instanceof APIError && error.uncertain) reload();
              if (
                !on &&
                error instanceof APIError &&
                error.status === 403 &&
                error.message.includes("feature_mode_allowed")
              )
                throw new Error(gateRefusal);
              throw error;
            }
          }}
        >
          {on
            ? "Turn managed TSIG mode off for the whole deployment? DANS stops managing TSIG keys and transfer keys, and PowerDNS-compatible TSIG writes are accepted again. Keys and attachments already in PowerDNS keep working. Stored managed keys are not used again: turning the mode back on starts empty."
            : "Turn managed TSIG mode on for the whole deployment? Managed keys start empty: keys already in PowerDNS appear as unmanaged, and keys from an earlier managed period are discarded. PowerDNS-compatible TSIG key and TSIG-ALLOW-AXFR writes will be rejected; use DANS instead. DANS stores TSIG secrets in its database, so database backups hold live secrets."}
        </ConfirmAction>
      )}
    </Container>
  );
}

function KeyList() {
  const [prefix, setPrefix] = useState(""),
    [search, setSearch] = useState(""),
    [create, setCreate] = useState(false),
    [selected, setSelected] = useState<{
      item: ManagedTSIGKey;
      action: string;
    } | null>(null),
    [secret, setSecret] = useState<TSIGSecret | null>(null);
  const page = usePage<ManagedTSIGKey>(
    queryPath(tsigKeysPath, { name_prefix: search }),
  );
  const item = selected?.item;
  return (
    <>
      <Failure error={page.error} onRetry={page.reload} />
      <Table
        trackBy="id"
        wrapLines
        items={page.items}
        loading={page.loading}
        loadingText="Loading TSIG keys"
        header={
          <Header
            variant="h2"
            description="Managed keys are stored by DANS; unmanaged keys exist only in PowerDNS. Secrets are shown only after creation, rotation, or an explicit audited reveal."
            actions={
              <Button variant="primary" onClick={() => setCreate(true)}>
                Create TSIG key
              </Button>
            }
          >
            Keys
          </Header>
        }
        filter={
          <div className="filter-grid">
            <Field
              label="Key name prefix"
              value={prefix}
              onChange={setPrefix}
              description="Literal, case-insensitive starts-with search."
            />
            <Button
              onClick={() => {
                setSearch(prefix);
                if (prefix === search) page.reload();
              }}
            >
              Search keys
            </Button>
          </div>
        }
        columnDefinitions={[
          { id: "name", header: "Name", cell: (item) => item.name },
          {
            id: "algorithm",
            header: "Algorithm",
            cell: (item) => item.algorithm || "—",
          },
          {
            id: "status",
            header: "Status",
            cell: (item) => statuses[item.status],
          },
          {
            id: "description",
            header: "Description",
            cell: (item) => item.description || "—",
          },
          {
            id: "attribution",
            header: "Updated",
            cell: (item) =>
              item.updated_at
                ? `${item.updated_at} · ${item.updated_by || "—"}`
                : "—",
          },
          {
            id: "actions",
            header: "Actions",
            cell: (item) => (
              <SpaceBetween direction="horizontal" size="xs">
                {(item.status === "managed"
                  ? ["Edit description", "Rotate", "Reveal", "Usage", "Delete"]
                  : ["Usage", "Delete"]
                ).map((action) => (
                  <Button
                    key={action}
                    ariaLabel={action + " " + item.name}
                    onClick={() => setSelected({ item, action })}
                  >
                    {action}
                  </Button>
                ))}
              </SpaceBetween>
            ),
          },
        ]}
        pagination={page.pagination}
        empty="No TSIG keys match."
      />
      {create && (
        <CreateKey close={() => setCreate(false)} reload={page.reload} />
      )}
      {item && selected.action === "Edit description" && (
        <DescribeKey
          item={item}
          close={() => setSelected(null)}
          reload={page.reload}
        />
      )}
      {item && selected.action === "Rotate" && (
        <RotateKey
          item={item}
          close={() => setSelected(null)}
          reload={page.reload}
        />
      )}
      {item && selected.action === "Usage" && (
        <Usage item={item} close={() => setSelected(null)} />
      )}
      {item && selected.action === "Delete" && (
        <DeleteKey
          item={item}
          close={() => setSelected(null)}
          reload={page.reload}
        />
      )}
      {item && selected.action === "Reveal" && (
        <ConfirmAction
          singleAttempt
          size="large"
          title="Reveal secret"
          close={() => setSelected(null)}
          action={async () => {
            const result = await revealTSIGKey(item.id);
            if (!result?.secret) throw new APIError(incomplete, 200, true);
            setSelected(null);
            setSecret(result);
          }}
        >
          Reveal the secret for {item.name}? This reveal is audited before the
          secret is read. It will be cleared when the view closes or you
          navigate away.
        </ConfirmAction>
      )}
      {secret && <SecretView value={secret} close={() => setSecret(null)} />}
    </>
  );
}

export function TSIGKeys() {
  const mode = useTSIGMode();
  return (
    <SpaceBetween size="l">
      <Header
        variant="h1"
        description="Deployment-wide TSIG mode, managed TSIG keys, and drift from PowerDNS."
      >
        TSIG keys
      </Header>
      <Failure error={mode.error} onRetry={mode.reload} />
      {mode.mode && <ModePanel mode={mode.mode} update={mode.setMode} reload={mode.reload} />}
      {mode.mode?.mode === "off" && (
        <Alert type="info" header="Managed TSIG mode is disabled">
          DANS does not manage TSIG keys or zone transfer keys. Manage them
          through the PowerDNS-compatible API, or enable managed TSIG mode.
        </Alert>
      )}
      {mode.mode?.mode === "on" && <KeyList key={mode.mode.epoch} />}
      {mode.mode?.mode === "on" && (
        <DriftPanel key={"drift-" + mode.mode.epoch} />
      )}
    </SpaceBetween>
  );
}

function KeyPicker({
  value,
  onChange,
}: {
  value: string;
  onChange: (value: string) => void;
}) {
  return (
    <RemoteSearchSelector<ManagedTSIGKey>
      path={tsigKeysPath}
      prefixParam="name_prefix"
      prefixLabel="Picker key name prefix"
      noun="transfer keys"
      label="Transfer key"
      value={value}
      onChange={onChange}
      options={(items) =>
        items
          .filter((item) => item.status === "managed")
          .map((item) => ({
            value: item.id,
            label: item.name + " · " + (item.description || "No description"),
          }))
      }
    />
  );
}

const undetachable =
  "This value is not a valid key name and cannot be detached through DANS.";

// sameKey lists the stored values one detach removes: every value that names
// the same key, whatever its spelling.
function sameKey(
  live: ZoneTransferKeyList | null,
  item: ZoneTransferKey,
): string[] {
  return (live?.items || [])
    .filter(
      (other) =>
        other.detach_id === item.detach_id &&
        other.status !== "missing_upstream",
    )
    .map((other) => other.value);
}

// The transfer-key panel appears only while managed TSIG mode is on.
export function TransferKeys({ zoneId }: { zoneId: string }) {
  const mode = useTSIGMode();
  if (mode.error && !mode.mode)
    return (
      <Failure
        error={"Transfer keys are unavailable: " + mode.error}
        onRetry={mode.reload}
      />
    );
  if (mode.mode?.mode !== "on") return null;
  return <ManagedTransferKeys zoneId={zoneId} />;
}

function ManagedTransferKeys({ zoneId }: { zoneId: string }) {
  const [live, setLive] = useState<ZoneTransferKeyList | null>(null),
    [error, setError] = useState(""),
    [notice, setNotice] = useState(""),
    [loading, setLoading] = useState(true),
    [editing, setEditing] = useState(false),
    [detaching, setDetaching] = useState<ZoneTransferKey | null>(null);
  // Each read and each attach or detach result takes a new generation, so a
  // read answered late cannot replace a newer list or its success notice.
  const generation = useRef(0);
  async function load() {
    const current = ++generation.current;
    setLoading(true);
    setError("");
    setNotice("");
    try {
      const result = await listZoneTransferKeys(zoneId);
      if (current === generation.current) setLive(result);
    } catch (error) {
      if (current !== generation.current) return;
      setLive(null);
      setError(managementError(error));
    } finally {
      if (current === generation.current) setLoading(false);
    }
  }
  function show(result: ZoneTransferKeyList, notice: string) {
    generation.current++;
    setLive(result);
    setLoading(false);
    setError("");
    setNotice(notice);
  }
  useEffect(() => {
    void load();
  }, [zoneId]);
  return (
    <SpaceBetween size="l">
      <Container
        header={
          <Header
            variant="h2"
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button onClick={load} disabled={loading}>
                  Reload transfer keys
                </Button>
                <Button onClick={() => setEditing(true)}>
                  Attach transfer key
                </Button>
              </SpaceBetween>
            }
          >
            Transfer keys
          </Header>
        }
      >
        <SpaceBetween size="m">
          <p>{transferWarning}</p>
          <Failure error={error} />
          {notice && <Alert type="success">{notice}</Alert>}
          <Table
            trackBy={(item) => item.status + ":" + item.value}
            wrapLines
            items={live?.items || []}
            loading={loading}
            loadingText="Loading live transfer keys"
            columnDefinitions={[
              {
                id: "value",
                header: "Metadata value",
                cell: (item) => item.value,
              },
              {
                id: "status",
                header: "Status",
                cell: (item) =>
                  transferStatuses[item.status] +
                  (item.detach_id ? "" : " · not a valid key name"),
              },
              {
                id: "description",
                header: "Description",
                cell: (item) => item.description || "—",
              },
              {
                id: "algorithm",
                header: "Algorithm",
                cell: (item) => item.algorithm || "—",
              },
              {
                id: "detach",
                header: "Actions",
                cell: (item) => (
                  <Button
                    ariaLabel={"Detach " + item.value}
                    disabled={!item.detach_id}
                    onClick={() => setDetaching(item)}
                  >
                    Detach
                  </Button>
                ),
              },
            ]}
            empty="No transfer keys."
          />
          {editing && (
            <AttachKey
              zoneId={zoneId}
              close={() => setEditing(false)}
              done={(result) => {
                setEditing(false);
                show(
                  result,
                  "Attach succeeded. Showing the observed live transfer-key list.",
                );
              }}
            />
          )}
          {detaching && (
            <ConfirmAction
              singleAttempt
              size="large"
              title="Detach transfer key"
              close={() => setDetaching(null)}
              action={async () => {
                // Only detach_id addresses the stored value: the route decodes
                // =XX escapes, so a raw value can name a different key.
                if (!detaching.detach_id) throw new Error(undetachable);
                const result = await detachZoneTransferKey(
                  zoneId,
                  detaching.detach_id,
                );
                if (!result?.items) throw new APIError(incomplete, 200, true);
                setDetaching(null);
                show(
                  result,
                  "Detach succeeded. Showing the observed live transfer-key list.",
                );
              }}
            >
              Detach {detaching.value}? Secondaries using it will lose transfer
              access.{" "}
              {sameKey(live, detaching).length > 1 &&
                "This removes every value naming the same key: " +
                  sameKey(live, detaching).join(", ") +
                  ". "}
              Other values, including unmanaged values, are preserved.{" "}
              {transferWarning}
            </ConfirmAction>
          )}
        </SpaceBetween>
      </Container>
      <DriftPanel zoneId={zoneId} resynced={load} />
    </SpaceBetween>
  );
}
function AttachKey({
  zoneId,
  close,
  done,
}: {
  zoneId: string;
  close: () => void;
  done: (result: ZoneTransferKeyList) => void;
}) {
  const [selected, setSelected] = useState(""),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [attempted, setAttempted] = useState(false);
  const pending = useRef(false);
  return (
    <Dialog
      title="Attach transfer key"
      close={close}
      busy={busy}
      footer={
        <SpaceBetween direction="horizontal" size="xs">
          <Button disabled={busy} onClick={close}>
            Cancel
          </Button>
          <Button
            variant="primary"
            loading={busy}
            disabled={!selected || attempted}
            onClick={async () => {
              if (pending.current || attempted || !selected) return;
              pending.current = true;
              setAttempted(true);
              setBusy(true);
              try {
                const result = await attachZoneTransferKey(zoneId, selected);
                if (!result?.items) throw new APIError(incomplete, 200, true);
                done(result);
              } catch (error) {
                setError(managementError(error));
              } finally {
                pending.current = false;
                setBusy(false);
              }
            }}
          >
            Save attachment
          </Button>
        </SpaceBetween>
      }
    >
      <p>{transferWarning}</p>
      <p>
        Save sends one attach request. Only managed keys can be attached. Other
        metadata values, including unmanaged values, are preserved.
      </p>
      <KeyPicker value={selected} onChange={setSelected} />
      <Failure error={error} />
    </Dialog>
  );
}
