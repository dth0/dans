package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/axfr"
)

func newAXFRCommand(options Options) *cobra.Command {
	root := &cobra.Command{Use: "axfr", Short: "Manage source-based transfer access (operator only)"}
	mode := &cobra.Command{Use: "mode", Short: "Show or switch managed AXFR source mode (operator only)"}
	mode.AddCommand(
		axfrCommand(options, "mode", "show", "Show managed AXFR source mode and its last change"),
		axfrCommand(options, "mode", "enable", "Enable managed AXFR sources with no attachments"),
		axfrCommand(options, "mode", "disable", "Disable source management without changing PowerDNS entries"),
	)
	root.AddCommand(mode)
	return root
}

func newAXFRGroupsCommand(options Options) *cobra.Command {
	root := &cobra.Command{Use: "axfr-groups", Short: "Manage reusable AXFR source groups (operator only)"}
	root.PersistentFlags().String("server", "localhost", "PowerDNS server ID")
	root.AddCommand(
		axfrCommand(options, "groups", "list", "List AXFR source groups by name prefix"),
		axfrCommand(options, "groups", "get GROUP_ID", "Show a source group and its revision"),
		axfrCommand(options, "groups", "create", "Create a source group from addresses, networks or AUTO-NS"),
		axfrCommand(options, "groups", "usage GROUP_ID", "List zones attached to a source group"),
		axfrCommand(options, "groups", "preview GROUP_ID", "Preview a group edit on every attached zone"),
		axfrCommand(options, "groups", "update GROUP_ID", "Apply a reviewed edit to the group and its attached zones"),
		axfrCommand(options, "groups", "delete GROUP_ID", "Delete an unattached source group"),
		axfrCommand(options, "groups", "drift", "Compare source groups with live PowerDNS metadata"),
		axfrCommand(options, "groups", "resync", "Repair managed AXFR sources across all zones"),
	)
	return root
}

func newZoneAXFRCommand(options Options) *cobra.Command {
	root := &cobra.Command{Use: "axfr-sources", Short: "Manage a zone's AXFR source contributions (operator only)"}
	root.AddCommand(
		axfrCommand(options, "zone", "list ZONE_ID", "Show a zone's AXFR sources and their contributors"),
		axfrCommand(options, "zone", "attach ZONE_ID GROUP_ID", "Attach a source group to a zone"),
		axfrCommand(options, "zone", "detach ZONE_ID GROUP_ID", "Detach a source group while preserving other contributions"),
		axfrCommand(options, "zone", "remove-unmanaged ZONE_ID SOURCE_ID", "Remove one unmanaged AXFR source contribution"),
		axfrCommand(options, "zone", "drift ZONE_ID", "Compare a zone's AXFR sources with PowerDNS"),
		axfrCommand(options, "zone", "resync ZONE_ID", "Repair a zone's managed AXFR sources"),
	)
	return root
}

func axfrCommand(options Options, scope, use, short string) *cobra.Command {
	fields := strings.Fields(use)
	op := fields[0]
	action := scope + " " + op
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(len(fields) - 1)}
	switch op {
	case "enable", "disable", "delete", "detach", "remove-unmanaged", "update", "resync":
		addConfirmationFlag(cmd)
	}
	switch action {
	case "groups list", "groups usage", "groups preview", "groups drift":
		addPageFlags(cmd)
	}
	if action == "groups list" {
		cmd.Flags().String("name-prefix", "", "Literal name prefix")
	}
	if op == "create" || op == "preview" || op == "update" {
		cmd.Flags().String("name", "", "Group name")
		cmd.Flags().String("description", "", "Group description")
		cmd.Flags().StringArray("source", nil, "IP address or CIDR network (repeatable)")
		cmd.Flags().Bool("auto-ns", false, "Include the zone's nameservers via AUTO-NS")
	}
	if op == "update" {
		cmd.Flags().String("preview-id", "", "Identifier of the reviewed change")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Lookup("confirm") != nil {
			if err := requireConfirmation(cmd); err != nil {
				return err
			}
		}
		var server, zone string
		var id api.ResourceID
		var err error
		if scope != "mode" {
			server, err = tsigServerID(cmd)
			if err != nil {
				return err
			}
		}
		if scope == "zone" {
			zone, err = checkedZoneID(args[0])
			if err != nil {
				return err
			}
		}
		if fields[len(fields)-1] == "GROUP_ID" {
			id, err = parseResourceID(args[len(args)-1])
			if err != nil {
				return err
			}
		}
		var limit *api.Limit
		var cursor *api.Cursor
		if cmd.Flags().Lookup("limit") != nil {
			limit, cursor, err = pageFlags(cmd)
			if err != nil {
				return err
			}
		}
		var def api.AXFRDefinition
		if cmd.Flags().Lookup("source") != nil {
			name, _ := cmd.Flags().GetString("name")
			desc, _ := cmd.Flags().GetString("description")
			auto, _ := cmd.Flags().GetBool("auto-ns")
			values, _ := cmd.Flags().GetStringArray("source")
			if strings.TrimSpace(name) == "" {
				return invocationFailure(fmt.Errorf("--name is required"))
			}
			if utf8.RuneCountInString(name) > 255 {
				return invocationFailure(fmt.Errorf("--name must not exceed 255 characters"))
			}
			if utf8.RuneCountInString(desc) > 1024 {
				return invocationFailure(fmt.Errorf("--description must not exceed 1024 characters"))
			}
			sources, err := axfr.Normalize(values, auto)
			if err != nil {
				return invocationFailure(err)
			}
			def = api.AXFRDefinition{Name: name, Description: &desc, AutoNs: &auto, Sources: &sources}
		}
		preview, _ := cmd.Flags().GetString("preview-id")
		if op == "update" && preview == "" {
			return invocationFailure(fmt.Errorf("--preview-id is required"))
		}
		var prefix *string
		if action == "groups list" {
			prefix, err = valueFlag(cmd, "name-prefix")
			if err != nil {
				return err
			}
			if prefix != nil && utf8.RuneCountInString(*prefix) > 255 {
				return invocationFailure(fmt.Errorf("--name-prefix must not exceed 255 characters"))
			}
		}
		config, client, err := onlineClient(cmd, options)
		if err != nil {
			return err
		}
		ctx := cmd.Context()
		switch action {
		case "mode show":
			response, err := client.GetAXFRModeWithResponse(ctx)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "mode enable":
			response, err := client.EnableAXFRModeWithResponse(ctx)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "mode disable":
			response, err := client.DisableAXFRModeWithResponse(ctx)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "groups list":
			response, err := client.ListAXFRGroupsWithResponse(ctx, server, &api.ListAXFRGroupsParams{Limit: limit, Cursor: cursor, NamePrefix: prefix})
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "groups create":
			response, err := client.CreateAXFRGroupWithResponse(ctx, server, def)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 201, response.JSON201)
		case "groups get":
			response, err := client.GetAXFRGroupWithResponse(ctx, server, id)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "groups update":
			response, err := client.UpdateAXFRGroupWithResponse(ctx, server, id, api.AXFRUpdate{Definition: def, PreviewId: preview})
			if err != nil {
				return transportFailure(action, err)
			}
			return emitAXFRProgress(cmd, config, action, response, response.JSON200, response.JSONDefault)
		case "groups delete":
			response, err := client.DeleteAXFRGroupWithResponse(ctx, server, id)
			if err != nil {
				return transportFailure(action, err)
			}
			if err := requireStatus(action, response, 204); err != nil {
				return err
			}
			return emitSuccess(cmd, config)
		case "groups usage":
			response, err := client.GetAXFRGroupUsageWithResponse(ctx, server, id, &api.GetAXFRGroupUsageParams{Limit: limit, Cursor: cursor})
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "groups preview":
			response, err := client.PreviewAXFRGroupWithResponse(ctx, server, id, &api.PreviewAXFRGroupParams{Limit: limit, Cursor: cursor}, def)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "groups drift":
			response, err := client.GetAXFRDriftWithResponse(ctx, server, &api.GetAXFRDriftParams{Limit: limit, Cursor: cursor})
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "groups resync":
			response, err := client.ResyncAXFRGroupsWithResponse(ctx, server)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitAXFRProgress(cmd, config, action, response, response.JSON200, response.JSONDefault)
		case "zone list":
			response, err := client.ListZoneAXFRSourcesWithResponse(ctx, server, zone)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "zone attach":
			response, err := client.AttachZoneAXFRGroupWithResponse(ctx, server, zone, id)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "zone detach":
			response, err := client.DetachZoneAXFRGroupWithResponse(ctx, server, zone, id)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "zone remove-unmanaged":
			response, err := client.RemoveUnmanagedAXFRSourceWithResponse(ctx, server, zone, args[1])
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "zone drift":
			response, err := client.GetZoneAXFRDriftWithResponse(ctx, server, zone)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitExpected(cmd, config, action, response, 200, response.JSON200)
		case "zone resync":
			response, err := client.ResyncZoneAXFRSourcesWithResponse(ctx, server, zone)
			if err != nil {
				return transportFailure(action, err)
			}
			return emitAXFRProgress(cmd, config, action, response, response.JSON200, response.JSONDefault)
		}
		return invocationFailure(fmt.Errorf("invalid AXFR operation"))
	}
	return cmd
}

func emitAXFRProgress(cmd *cobra.Command, config Config, action string, response apiResponse, result *api.AXFRProgress, failure *api.AXFRFailure) error {
	if failure != nil && failure.Progress != nil {
		progress, _ := json.Marshal(failure.Progress)
		detail := failure.Error
		if failure.Errors != nil && len(*failure.Errors) != 0 {
			detail += ": " + strings.Join(*failure.Errors, "; ")
		}
		return runtimeFailure(fmt.Errorf("%s: %s: %s", action, detail, progress))
	}
	return emitExpected(cmd, config, action, response, 200, result)
}
