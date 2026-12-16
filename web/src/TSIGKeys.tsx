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
  deleteTSIGKeyDescription,
  detachZoneTransferKey,
  attachZoneTransferKey,
  getTSIGKeyUsage,
  listZoneTransferKeys,
  putTSIGKeyDescription,
  revealTSIGKey,
  tsigKeysPath,
  type DescribedTSIGKey,
  type TSIGAlgorithm,
  type TSIGKeyZone,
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

const statuses = {
  described: "Described",
  undescribed: "No description",
  orphaned: "Orphaned description",
};
const transferWarning =
  "Changes are not atomic with direct PowerDNS metadata writes: a concurrent direct write can be overwritten. DANS reports only the observed result and never retries or reconciles automatically.";
const incomplete =
  "The API confirmed success but its result was incomplete. Read the current state before another write. This request was not retried.";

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
    [created, setCreated] = useState<Awaited<
      ReturnType<typeof createTSIGKey>
    > | null>(null),
    [busy, setBusy] = useState(false),
    [error, setError] = useState(""),
    [blocked, setBlocked] = useState(false);
  const pending = useRef(false);
  if (created)
    return (
      <SecretView
        value={created}
        close={close}
        warning={
          !created.description_recorded
            ? "The key exists, but its description was not stored. Add a description from the key list after closing this view."
            : undefined
        }
      />
    );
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
            disabled={busy || blocked}
          />
        </FormField>
      )}
    </Dialog>
  );
}

function DescribeKey({
  item,
  close,
  reload,
}: {
  item: DescribedTSIGKey;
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

function Usage({ item, close }: { item: DescribedTSIGKey; close: () => void }) {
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
function ZoneReferences({ zones }: { zones: TSIGKeyZone[] }) {
  return zones.length ? (
    <ul>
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

function DeleteKey({
  item,
  close,
  reload,
}: {
  item: DescribedTSIGKey;
  close: () => void;
  reload: () => void;
}) {
  const [zones, setZones] = useState<TSIGKeyZone[] | null>(null),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [attempted, setAttempted] = useState(false),
    [flow, setFlow] = useState(false),
    [results, setResults] = useState<Record<string, string>>({}),
    [confirm, setConfirm] = useState<TSIGKeyZone | null>(null),
    [stopped, setStopped] = useState(false),
    [failure, setFailure] = useState<"" | "unknown" | "refused">(""),
    [deleting, setDeleting] = useState(false);
  const pending = useRef(false);
  const allDetached =
    !!zones?.length && zones.every((zone) => results[zone.id] === "Detached");
  const next = zones?.find((zone) => !results[zone.id]);
  async function remove() {
    if (pending.current) return;
    pending.current = true;
    setAttempted(true);
    setBusy(true);
    setError("");
    try {
      await deleteTSIGKey(item.id);
      reload();
      close();
    } catch (error) {
      setError(managementError(error));
      if (
        error instanceof APIError &&
        error.status === 409 &&
        error.zones?.length
      ) {
        setZones(error.zones);
        setFlow(false);
        setResults({});
        setStopped(false);
      } else
        setFailure(
          error instanceof APIError && error.uncertain ? "unknown" : "refused",
        );
    } finally {
      pending.current = false;
      setBusy(false);
      setDeleting(false);
    }
  }
  return (
    <>
      <Dialog
        title="Delete TSIG key"
        close={close}
        busy={busy}
        footer={
          <SpaceBetween direction="horizontal" size="xs">
            <Button disabled={busy} onClick={close}>
              Done
            </Button>
            {!zones && (
              <Button
                variant="primary"
                disabled={attempted}
                loading={busy}
                onClick={remove}
              >
                Confirm delete key
              </Button>
            )}
            {zones && !flow && (
              <Button onClick={() => setFlow(true)}>
                Detach from all and delete
              </Button>
            )}
            {flow && next && !stopped && (
              <Button disabled={busy} onClick={() => setConfirm(next)}>
                Confirm detach from {next.name}
              </Button>
            )}
            {flow && allDetached && !stopped && !failure && (
              <Button disabled={busy} onClick={() => setDeleting(true)}>
                Review deletion again
              </Button>
            )}
          </SpaceBetween>
        }
      >
        <Alert type="warning">
          Delete {item.name}? Secondaries using this key will lose transfer
          access. The server refuses deletion while zones reference it. No
          cascading writes are performed without a new confirmation for each
          zone.
        </Alert>
        <Failure error={error} />
        {failure && (
          <Alert type="error">
            {failure === "unknown"
              ? "The outcome of this deletion is unknown. The key may or may not have been deleted."
              : "This request did not delete the key."}{" "}
            This view offers no further delete. Inspect live state and start a
            new action.
          </Alert>
        )}
        {zones && (
          <>
            <Header variant="h2">Referencing zones</Header>
            <ZoneReferences zones={zones} />
          </>
        )}
        {flow && (
          <>
            <p>{transferWarning}</p>
            <p>
              Confirm each detach in sequence, then explicitly confirm deletion
              again. The first failure stops the flow; no mutation is retried.
            </p>
            <ul aria-label="Detach results">
              {zones?.map((zone) => (
                <li key={zone.id}>
                  {zone.name}: {results[zone.id] || "Not attempted"}
                </li>
              ))}
            </ul>
            {stopped && (
              <Alert type="error">
                Detach flow stopped. The key was not deleted. Inspect live state
                before starting a new action.
              </Alert>
            )}
          </>
        )}
      </Dialog>
      {confirm && (
        <ConfirmAction
          singleAttempt
          size="large"
          title="Detach transfer key"
          close={() => setConfirm(null)}
          action={async () => {
            setBusy(true);
            setResults((r) => ({ ...r, [confirm.id]: "Detaching…" }));
            try {
              const result = await detachZoneTransferKey(confirm.id, item.id);
              if (!result?.items) throw new APIError(incomplete, 200, true);
              setResults((r) => ({ ...r, [confirm.id]: "Detached" }));
              setConfirm(null);
            } catch (error) {
              setResults((r) => ({
                ...r,
                [confirm.id]: "Failed: " + managementError(error),
              }));
              setStopped(true);
              setConfirm(null);
            } finally {
              setBusy(false);
            }
          }}
        >
          Detach {item.name} from {confirm.name}? This secondary will lose
          transfer access. {transferWarning}
        </ConfirmAction>
      )}
      {deleting && (
        <ConfirmAction
          singleAttempt
          size="large"
          title="Confirm delete key"
          close={() => setDeleting(false)}
          action={remove}
        >
          All listed zones were detached. Delete {item.name} now? Secondaries
          using the key will lose transfer access. The server scans references
          again.
        </ConfirmAction>
      )}
    </>
  );
}

export function TSIGKeys() {
  const [prefix, setPrefix] = useState(""),
    [search, setSearch] = useState(""),
    [create, setCreate] = useState(false),
    [selected, setSelected] = useState<{
      item: DescribedTSIGKey;
      action: string;
    } | null>(null),
    [secret, setSecret] = useState<TSIGSecret | null>(null);
  const page = usePage<DescribedTSIGKey>(
    queryPath(tsigKeysPath, { name_prefix: search }),
  );
  const item = selected?.item;
  return (
    <SpaceBetween size="l">
      <Failure error={page.error} onRetry={page.reload} />
      <Table
        variant="full-page"
        trackBy="id"
        wrapLines
        items={page.items}
        loading={page.loading}
        loadingText="Loading TSIG keys"
        header={
          <Header
            variant="h1"
            description="Live PowerDNS keys and DANS descriptions. Secrets are shown only after creation or an explicit audited reveal."
            actions={
              <Button variant="primary" onClick={() => setCreate(true)}>
                Create TSIG key
              </Button>
            }
          >
            TSIG keys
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
            header: "Description updated",
            cell: (item) =>
              item.description_updated_at
                ? `${item.description_updated_at} · ${item.description_updated_by || "—"}`
                : "—",
          },
          {
            id: "actions",
            header: "Actions",
            cell: (item) => (
              <SpaceBetween direction="horizontal" size="xs">
                {(item.status === "orphaned"
                  ? ["Remove orphaned description", "Usage"]
                  : ["Edit description", "Reveal", "Usage", "Delete"]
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
      {item && selected.action === "Remove orphaned description" && (
        <ConfirmAction
          singleAttempt
          size="large"
          title="Remove orphaned description"
          close={() => setSelected(null)}
          action={async () => {
            await deleteTSIGKeyDescription(item.id);
            page.reload();
            setSelected(null);
          }}
        >
          Remove the orphaned description for {item.name}? No current key is
          deleted.
        </ConfirmAction>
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
    <RemoteSearchSelector<DescribedTSIGKey>
      path={tsigKeysPath}
      prefixParam="name_prefix"
      prefixLabel="Picker key name prefix"
      noun="transfer keys"
      label="Transfer key"
      value={value}
      onChange={onChange}
      options={(items) =>
        items
          .filter((item) => item.status !== "orphaned")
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
    .filter((other) => other.detach_id === item.detach_id)
    .map((other) => other.value);
}

export function TransferKeys({ zoneId }: { zoneId: string }) {
  const [live, setLive] = useState<ZoneTransferKeyList | null>(null),
    [error, setError] = useState(""),
    [notice, setNotice] = useState(""),
    [loading, setLoading] = useState(true),
    [editing, setEditing] = useState(false),
    [detaching, setDetaching] = useState<ZoneTransferKey | null>(null);
  async function load() {
    setLoading(true);
    setError("");
    try {
      setLive(await listZoneTransferKeys(zoneId));
    } catch (error) {
      setError(managementError(error));
    } finally {
      setLoading(false);
    }
  }
  useEffect(() => {
    void load();
  }, [zoneId]);
  return (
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
          trackBy="value"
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
                item.status === "resolved"
                  ? "Resolved"
                  : item.detach_id
                    ? "Unresolved"
                    : "Unresolved · not a valid key name",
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
              setLive(result);
              setEditing(false);
              setNotice(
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
              setLive(result);
              setDetaching(null);
              setNotice(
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
            Other values, including unresolved values, are preserved.{" "}
            {transferWarning}
          </ConfirmAction>
        )}
      </SpaceBetween>
    </Container>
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
        Save sends one attach request. Other metadata values, including
        unresolved values, are preserved.
      </p>
      <KeyPicker value={selected} onChange={setSelected} />
      <Failure error={error} />
    </Dialog>
  );
}
