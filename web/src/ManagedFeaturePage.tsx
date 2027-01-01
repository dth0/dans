import { useEffect, useState, type ReactNode } from "react";
import Alert from "@cloudscape-design/components/alert";
import Button from "@cloudscape-design/components/button";
import Container from "@cloudscape-design/components/container";
import Header from "@cloudscape-design/components/header";
import SpaceBetween from "@cloudscape-design/components/space-between";
import { Failure } from "./controls.tsx";
import { ConfirmAction, managementError } from "./management-controls.tsx";
import { APIError, type FeatureMode } from "./api.ts";

export function useFeatureMode<T extends FeatureMode>(
  get: () => Promise<T>,
  change: (enable: boolean) => Promise<T>,
) {
  const [mode, setMode] = useState<T | null>(null),
    [error, setError] = useState(""),
    [revision, setRevision] = useState(0);
  const reload = () => setRevision((r) => r + 1);
  useEffect(() => {
    let active = true;
    setError("");
    get()
      .then((value) => {
        if (active) setMode(value);
      })
      .catch((error) => {
        if (active) {
          setMode(null);
          setError(managementError(error));
        }
      });
    return () => {
      active = false;
    };
  }, [get, revision]);
  async function switchMode(enable: boolean) {
    try {
      const value = await change(enable);
      if (
        !value ||
        !["on", "off"].includes(value.mode) ||
        typeof value.epoch !== "number" ||
        typeof value.enable_allowed !== "boolean"
      )
        throw new APIError(
          "The API confirmed success but its result was incomplete. Read the current state before another write. This request was not retried.",
          200,
          true,
        );
      setMode(value);
    } catch (error) {
      if (error instanceof APIError && error.uncertain) reload();
      throw error;
    }
  }
  return { mode, error, reload, switchMode };
}

interface ManagedFeaturePageProps {
  title: string;
  description: string;
  feature: string;
  mode: FeatureMode | null;
  error?: string;
  onRetry?: () => void;
  disabledMessage: ReactNode;
  confirmation: ReactNode;
  onSwitch: (enable: boolean) => Promise<void>;
  actionLabel?: string;
  confirmTitle?: string;
  confirmSize?: "medium" | "large";
  children: ReactNode;
}

export function ManagedFeaturePage({
  title,
  description,
  feature,
  mode,
  error,
  onRetry,
  disabledMessage,
  confirmation,
  onSwitch,
  actionLabel,
  confirmTitle,
  confirmSize,
  children,
}: ManagedFeaturePageProps) {
  const [confirm, setConfirm] = useState(false);
  useEffect(() => {
    if (!mode) setConfirm(false);
  }, [mode]);
  const on = mode?.mode === "on";
  const heading = `Managed ${feature} mode`;
  async function confirmSwitch() {
    try {
      await onSwitch(!on);
    } catch (error) {
      if (
        !on &&
        error instanceof APIError &&
        error.status === 403 &&
        error.message.includes("feature_mode_allowed")
      )
        throw new Error(
          `This instance's configuration does not allow enabling feature modes such as managed ${feature} mode. A platform operator must set feature_mode_allowed on every DANS instance.`,
        );
      throw error;
    }
  }
  const action =
    actionLabel ?? `${on ? "Disable" : "Enable"} managed ${feature} mode`;
  return (
    <SpaceBetween size="l">
      <Header variant="h1" description={description}>
        {title}
      </Header>
      {error && <Failure error={error} onRetry={onRetry} />}
      {mode && (
        <Container
          header={
            <Header
              variant="h2"
              actions={
                <Button
                  disabled={!on && !mode.enable_allowed}
                  onClick={() => setConfirm(true)}
                >
                  {action}
                </Button>
              }
            >
              {heading}
            </Header>
          }
        >
          <SpaceBetween size="s">
            <p aria-label={`${heading} state`}>
              {heading} is {mode.mode} · epoch {mode.epoch}
              {mode.changed_at
                ? ` · changed ${mode.changed_at} by ${mode.changed_by || "—"}`
                : ""}
            </p>
            {!on && !mode.enable_allowed && (
              <Alert type="info">
                This instance's configuration does not allow enabling feature
                modes such as managed {feature} mode (feature_mode_allowed).
              </Alert>
            )}
          </SpaceBetween>
          {confirm && (
            <ConfirmAction
              title={confirmTitle ?? action}
              size={confirmSize}
              singleAttempt
              close={() => setConfirm(false)}
              action={confirmSwitch}
              done={() => setConfirm(false)}
            >
              {confirmation}
            </ConfirmAction>
          )}
        </Container>
      )}
      {mode?.mode === "off" && (
        <Alert type="info" header={`${heading} is disabled`}>
          {disabledMessage}
        </Alert>
      )}
      {mode?.mode === "on" && (
        <SpaceBetween size="l" key={mode.epoch}>
          {children}
        </SpaceBetween>
      )}
    </SpaceBetween>
  );
}
