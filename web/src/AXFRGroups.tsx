import { useEffect, useState, type ReactNode } from "react";
import Alert from "@cloudscape-design/components/alert";
import Button from "@cloudscape-design/components/button";
import Checkbox from "@cloudscape-design/components/checkbox";
import Container from "@cloudscape-design/components/container";
import Header from "@cloudscape-design/components/header";
import Modal from "@cloudscape-design/components/modal";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import {
  APIError,
  queryPath,
  sourcesAPI as api,
  axfrGroupsPath as groupPath,
  type SourceGroup,
  type SourceReport,
  type SourceProgress,
  type ZoneSources,
} from "./api.ts";
import { Failure, Field } from "./controls.tsx";
import { ManagedFeaturePage, useFeatureMode } from "./ManagedFeaturePage.tsx";
import {
  ConfirmAction,
  RemoteSearchSelector,
  managementError,
  usePage,
} from "./management-controls.tsx";

const permissions =
  "IP sources grant access independently of TSIG and server-wide allowances. PowerDNS evaluates AUTO-NS against each zone's nameservers.";

function Progress({ value }: { value: SourceProgress }) {
  return (
    <Alert type={value.unknown || value.failed ? "warning" : "success"}>
      {(
        ["applied", "unchanged", "failed", "unknown", "unattempted"] as const
      ).map((key) => {
        const v = value[key];
        return v?.length ? (
          <div key={key}>
            {key[0].toUpperCase() + key.slice(1)}:{" "}
            {typeof v === "string" ? v : v.join(", ")}
          </div>
        ) : null;
      })}
      {!value.applied.length &&
        !value.failed &&
        !value.unknown &&
        "No metadata changes required."}
    </Alert>
  );
}

function Changes({ report }: { report: SourceReport }) {
  return (
    <Table
      wrapLines
      variant="embedded"
      items={report.zones}
      empty="No zone differences on this page."
      columnDefinitions={[
        { minWidth: 120, header: "Zone", cell: (z) => z.zone },
        {
          minWidth: 120,
          header: "Add",
          cell: (z) => z.add.join(", ") || "None",
        },
        {
          minWidth: 120,
          header: "Remove",
          cell: (z) => z.remove.join(", ") || "None",
        },
        {
          minWidth: 120,
          header: "Retained",
          cell: (z) => z.retained.join(", ") || "None",
        },
        {
          minWidth: 120,
          header: "Unmanaged",
          cell: (z) => z.unmanaged.join(", ") || "None",
        },
      ]}
    />
  );
}

function partial(e: unknown) {
  if (e instanceof APIError)
    return (e.body as { progress?: SourceProgress } | undefined)?.progress;
}

function Recovery({ zone, reload }: { zone?: string; reload: () => void }) {
  const [report, setReport] = useState<SourceReport>(),
    [result, setResult] = useState<SourceProgress>(),
    [confirm, setConfirm] = useState(false),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false);
  async function drift(cursor = "") {
    setBusy(true);
    setError("");
    setReport(undefined);
    try {
      const page = await api.drift(zone, cursor);
      if (!Array.isArray(page?.zones) || page.next_cursor === undefined)
        throw new Error("Incomplete comparison.");
      setReport(page);
    } catch (e) {
      setError("Drift unknown. " + managementError(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <SpaceBetween size="s">
      <SpaceBetween direction="horizontal" size="xs">
        <Button
          loading={busy}
          onClick={() => {
            setResult(undefined);
            void drift();
          }}
        >
          Check AXFR drift
        </Button>
        {report && (
          <Button onClick={() => setConfirm(true)}>Resync AXFR sources</Button>
        )}
      </SpaceBetween>
      <Failure error={error} />
      {result && <Progress value={result} />}
      {report && <Changes report={report} />}
      {report?.next_cursor && (
        <Button onClick={() => drift(report.next_cursor!)}>
          Next drift page
        </Button>
      )}
      {confirm && (
        <ConfirmAction
          title="Confirm resync"
          singleAttempt
          close={() => setConfirm(false)}
          action={async () => {
            setConfirm(false);
            setBusy(true);
            setResult(undefined);
            setReport(undefined);
            try {
              setResult(await api.resync(zone));
              reload();
            } catch (e) {
              const progress = partial(e);
              setResult(progress);
              setError(managementError(e));
              if (zone && (progress || (e instanceof APIError && e.uncertain)))
                reload();
            } finally {
              setBusy(false);
            }
          }}
        >
          Apply managed additions and removals to{" "}
          {zone ? "this zone" : "all managed zones, not only this page"}.
          Unmanaged entries will remain.
        </ConfirmAction>
      )}
    </SpaceBetween>
  );
}

function Mode({ zoneId, children }: { zoneId?: string; children: ReactNode }) {
  const { mode, error, reload, switchMode } = useFeatureMode(
    api.mode,
    api.switchMode,
  );
  const on = mode?.mode === "on";
  if (zoneId) {
    if (error)
      return (
        <Failure
          error={"AXFR sources unavailable: " + error}
          onRetry={reload}
        />
      );
    return on ? <>{children}</> : null;
  }
  return (
    <ManagedFeaturePage
      title="AXFR sources"
      description={permissions}
      feature="AXFR source"
      mode={mode}
      actionLabel={on ? "Disable AXFR source mode" : "Enable AXFR source mode"}
      confirmTitle={on ? "Confirm disable" : "Confirm enable"}
      error={error}
      onRetry={reload}
      onSwitch={switchMode}
      disabledMessage="DANS does not manage AXFR source groups or zone attachments. Manage ALLOW-AXFR-FROM through the PowerDNS-compatible API, or enable managed AXFR source mode."
      confirmation="Switching leaves current PowerDNS permissions intact. Enabling keeps group definitions but clears attachments and ownership. Existing entries become unmanaged. While enabled, DANS blocks direct ALLOW-AXFR-FROM writes through the gateway."
    >
      {children}
    </ManagedFeaturePage>
  );
}

function Editor({
  group,
  close,
  saved,
}: {
  group?: SourceGroup;
  close: () => void;
  saved: (progress?: SourceProgress, detail?: string) => void;
}) {
  const [name, setName] = useState(group?.name || ""),
    [description, setDescription] = useState(group?.description || ""),
    [sources, setSources] = useState(group?.sources.join(", ") || ""),
    [auto, setAuto] = useState(group?.auto_ns || false);
  const [review, setReview] = useState<SourceReport>(),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false);
  async function submit() {
    setBusy(true);
    setError("");
    const def = {
      name: name.trim(),
      description,
      auto_ns: auto,
      sources: sources.split(/[,\s]+/).filter(Boolean),
    };
    try {
      if (!group) {
        await api.create(def);
        saved();
        return;
      }
      if (!review || review.next_cursor) {
        const page = await api.preview(
          group.id,
          def,
          review?.next_cursor || "",
        );
        if (
          !page?.preview_id ||
          (review && review.preview_id !== page.preview_id)
        )
          throw new Error("Preview changed. Review again.");
        setReview(page);
        return;
      }
      const result = await api.update(group.id, def, review.preview_id!);
      saved(result);
    } catch (e) {
      const progress = partial(e);
      if (progress) {
        saved(progress, managementError(e));
        return;
      }
      setReview(undefined);
      setError(
        review && e instanceof APIError && e.status === 409
          ? "Review no longer valid. Preview changes again. " + e.message
          : managementError(e),
      );
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal
      visible
      size="large"
      header={group ? "Edit source group" : "Create source group"}
      closeAriaLabel="Close group editor"
      onDismiss={() => {
        if (!busy) close();
      }}
      footer={
        <SpaceBetween direction="horizontal" size="xs">
          <Button disabled={busy} onClick={close}>
            Cancel
          </Button>
          {review && (
            <Button disabled={busy} onClick={() => setReview(undefined)}>
              Back to edit
            </Button>
          )}
          <Button
            variant="primary"
            loading={busy}
            disabled={!name.trim() || (!auto && !sources.trim())}
            onClick={submit}
          >
            {!group
              ? "Create group"
              : !review
                ? "Preview changes"
                : review.next_cursor
                  ? "Next preview page"
                  : "Confirm and apply"}
          </Button>
        </SpaceBetween>
      }
    >
      <SpaceBetween size="m">
        <Failure error={error} />
        {review ? (
          <div>
            <strong>{name}</strong>:{" "}
            {[
              ...sources.split(/[,\s]+/).filter(Boolean),
              ...(auto ? ["AUTO-NS"] : []),
            ].join(", ")}
            {description && <div>{description}</div>}
          </div>
        ) : (
          <>
            <Field
              label="Group name"
              value={name}
              onChange={setName}
              disabled={busy || !!review}
            />
            <Field
              label="Description"
              value={description}
              onChange={setDescription}
              disabled={busy || !!review}
            />
            <Field
              label="Addresses and networks"
              description="Separate IPv4, IPv6 or CIDR entries with commas."
              value={sources}
              onChange={setSources}
              disabled={busy || !!review}
            />
            <Checkbox
              checked={auto}
              disabled={busy || !!review}
              onChange={(e) => setAuto(e.detail.checked)}
            >
              Include AUTO-NS
            </Checkbox>
            <div>
              PowerDNS evaluates the zone's nameservers. AUTO-NS can be used
              alone.
            </div>
          </>
        )}
        {review && (
          <>
            <Alert type="info">
              Review every page. Confirmation applies this definition to all
              attached zones.
            </Alert>
            <Changes report={review} />
          </>
        )}
      </SpaceBetween>
    </Modal>
  );
}

function Usage({ group, close }: { group: SourceGroup; close: () => void }) {
  const [page, setPage] = useState<{
      zones: string[];
      next_cursor: string | null;
    }>(),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false);
  async function load(cursor: string) {
    setBusy(true);
    setError("");
    try {
      setPage(await api.usage(group.id, cursor));
    } catch (e) {
      setError(managementError(e));
    } finally {
      setBusy(false);
    }
  }
  useEffect(() => {
    void load("");
  }, [group.id]);
  return (
    <Modal
      visible
      header={"Zones using " + group.name}
      onDismiss={close}
      closeAriaLabel="Close usage"
    >
      <Failure error={error} />
      {page && (page.zones.join(", ") || "No attachments.")}
      {page?.next_cursor && (
        <Button loading={busy} onClick={() => load(page.next_cursor!)}>
          Next zones
        </Button>
      )}
    </Modal>
  );
}

function Groups() {
  const [prefix, setPrefix] = useState(""),
    [edit, setEdit] = useState<SourceGroup | "new">(),
    [usage, setUsage] = useState<SourceGroup>(),
    [deleting, setDeleting] = useState<SourceGroup>(),
    [detail, setDetail] = useState(""),
    [result, setResult] = useState<SourceProgress>();
  const page = usePage<SourceGroup>(
    queryPath(groupPath, { name_prefix: prefix }),
  );
  return (
    <SpaceBetween size="m">
      <Failure error={page.error} onRetry={page.reload} />
      <Failure error={detail} />
      {result && <Progress value={result} />}
      <Table
        wrapLines
        trackBy="id"
        loading={page.loading}
        loadingText="Loading source groups"
        items={page.items}
        pagination={page.pagination}
        header={
          <Header
            actions={
              <Button variant="primary" onClick={() => setEdit("new")}>
                Create source group
              </Button>
            }
          >
            Source groups
          </Header>
        }
        filter={
          <Field
            label="Group name prefix"
            value={prefix}
            onChange={setPrefix}
          />
        }
        empty="No source groups found."
        columnDefinitions={[
          {
            header: "Name",
            cell: (g) => (
              <>
                <strong>{g.name}</strong>
                <div>{g.description}</div>
              </>
            ),
          },
          {
            header: "Sources",
            cell: (g) =>
              [...g.sources, ...(g.auto_ns ? ["AUTO-NS"] : [])].join(", "),
          },
          {
            minWidth: 130,
            header: "Actions",
            cell: (g) => (
              <SpaceBetween size="xs" direction="horizontal">
                <Button onClick={() => setEdit(g)}>Edit</Button>
                <Button onClick={() => setUsage(g)}>Usage</Button>
                <Button onClick={() => setDeleting(g)}>Delete</Button>
              </SpaceBetween>
            ),
          },
        ]}
      />
      <Recovery
        reload={() => {
          setResult(undefined);
          setDetail("");
          page.reload();
        }}
      />
      {edit && (
        <Editor
          group={edit === "new" ? undefined : edit}
          close={() => setEdit(undefined)}
          saved={(p, message) => {
            setDetail(message || "");
            setEdit(undefined);
            setResult(p);
            page.reload();
          }}
        />
      )}
      {usage && <Usage group={usage} close={() => setUsage(undefined)} />}
      {deleting && (
        <ConfirmAction
          title="Delete source group"
          singleAttempt
          close={() => setDeleting(undefined)}
          action={async () => {
            try {
              await api.delete(deleting.id);
            } catch (e) {
              if (e instanceof APIError && e.status === 409) {
                setDeleting(undefined);
                setUsage(deleting);
                return;
              }
              throw e;
            }
          }}
          done={() => {
            setDeleting(undefined);
            page.reload();
          }}
        >
          Delete {deleting.name}? Attached groups cannot be deleted. Detach each
          zone first.
        </ConfirmAction>
      )}
    </SpaceBetween>
  );
}
export function AXFRGroups() {
  return (
    <Mode>
      <Groups />
    </Mode>
  );
}

function Sources({ id }: { id: string }) {
  const [view, setView] = useState<ZoneSources>(),
    [error, setError] = useState(""),
    [writeError, setWriteError] = useState(""),
    [revision, setRevision] = useState(0),
    [selection, setSelection] = useState(""),
    [picking, setPicking] = useState(false),
    [busy, setBusy] = useState(false);
  const [remove, setRemove] = useState<{
    id: string;
    label: string;
    group: boolean;
  }>();
  const reload = () => setRevision((r) => r + 1);
  async function changeSources(change: Promise<ZoneSources>) {
    setWriteError("");
    try {
      setView(await change);
    } catch (error) {
      // Attachment policy can be saved even when propagation was refused.
      if (
        error instanceof APIError &&
        (error.uncertain || error.status >= 500 || error.status === 409)
      ) {
        setPicking(false);
        setSelection("");
        reload();
      }
      throw error;
    }
  }
  useEffect(() => {
    let active = true;
    setError("");
    setView(undefined);
    api
      .zone(id)
      .then((v) => {
        if (active) setView(v);
      })
      .catch((e) => {
        if (active) setError(managementError(e));
      });
    return () => {
      active = false;
    };
  }, [id, revision]);
  return (
    <Container
      header={
        <Header
          variant="h2"
          description={permissions}
          actions={
            <Button disabled={!view || busy} onClick={() => setPicking(true)}>
              Attach source group
            </Button>
          }
        >
          AXFR sources
        </Header>
      }
    >
      <SpaceBetween size="m">
        <Failure error={error} onRetry={reload} />
        <Failure error={writeError} />
        {picking && (
          <RemoteSearchSelector<SourceGroup>
            path={groupPath}
            prefixParam="name_prefix"
            prefixLabel="Group prefix"
            noun="source groups"
            label="Source group"
            value={selection}
            onChange={setSelection}
            options={(items) =>
              items
                .filter((g) => !view?.groups.some((a) => a.id === g.id))
                .map((g) => ({ label: g.name, value: g.id }))
            }
          />
        )}
        {picking && (
          <SpaceBetween direction="horizontal" size="xs">
            <Button
              disabled={busy}
              onClick={() => {
                setPicking(false);
                setSelection("");
              }}
            >
              Cancel
            </Button>
            <Button
              variant="primary"
              disabled={!selection}
              loading={busy}
              onClick={async () => {
                setBusy(true);

                try {
                  await changeSources(api.attach(id, selection));
                  setPicking(false);
                  setSelection("");
                } catch (e) {
                  setWriteError(managementError(e));
                } finally {
                  setBusy(false);
                }
              }}
            >
              Save attachment
            </Button>
          </SpaceBetween>
        )}
        <SpaceBetween size="xs" direction="horizontal">
          {view?.groups.map((g) => (
            <Button
              key={g.id}
              disabled={busy}
              onClick={() =>
                setRemove({ id: g.id, label: g.name, group: true })
              }
            >
              Detach {g.name}
            </Button>
          ))}
        </SpaceBetween>
        <Table
          variant="embedded"
          wrapLines
          items={view?.sources || []}
          loading={!view && !error}
          loadingText="Loading sources"
          empty="No AXFR source entries."
          columnDefinitions={[
            { header: "Source", cell: (v) => v.value },
            {
              header: "Contributors",
              cell: (v) =>
                [...v.groups, ...(v.unmanaged ? ["Unmanaged"] : [])].join(
                  ", ",
                ) || "DANS",
            },
            { header: "Status", cell: (v) => v.status },
            {
              minWidth: 200,
              header: "Actions",
              cell: (v) =>
                v.remove_id && (
                  <Button
                    disabled={busy}
                    onClick={() =>
                      setRemove({
                        id: v.remove_id!,
                        label: v.value,
                        group: false,
                      })
                    }
                  >
                    Remove unmanaged
                  </Button>
                ),
            },
          ]}
        />
        <Recovery zone={id} reload={reload} />
        {remove && (
          <ConfirmAction
            title={remove.group ? "Confirm detach" : "Confirm removal"}
            singleAttempt
            close={() => setRemove(undefined)}
            action={async () => {
              await changeSources(
                remove.group
                  ? api.detach(id, remove.id)
                  : api.remove(id, remove.id),
              );
            }}
            done={() => setRemove(undefined)}
          >
            Remove {remove.label} from {view?.zone}? Entries required by another
            contributor remain.
          </ConfirmAction>
        )}
      </SpaceBetween>
    </Container>
  );
}

export function ZoneAXFR({ zoneId }: { zoneId: string }) {
  return (
    <Mode zoneId={zoneId}>
      <Sources id={zoneId} />
    </Mode>
  );
}
