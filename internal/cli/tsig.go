package cli

import (
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/tsigkey"
	"github.com/spf13/cobra"
)

// The API's request limits, checked before sending: the secret is ASCII
// Base64, so its length in bytes is its length in characters.
const (
	maxTSIGNamePrefix = 255
	maxTSIGSecret     = 1024
)

func newTSIGKeysCommand(options Options) *cobra.Command {
	keys := &cobra.Command{Use: "tsig-keys", Short: "Manage TSIG keys and descriptions (operator only)"}
	keys.PersistentFlags().String("server", "localhost", "PowerDNS server ID")

	list := &cobra.Command{
		Use: "list", Short: "List TSIG keys and orphaned descriptions", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			limit, cursor, err := pageFlags(cmd)
			if err != nil {
				return err
			}
			prefix, err := valueFlag(cmd, "name-prefix")
			if err != nil {
				return err
			}
			if prefix != nil && utf8.RuneCountInString(*prefix) > maxTSIGNamePrefix {
				return invocationFailure(fmt.Errorf("--name-prefix must be at most %d characters", maxTSIGNamePrefix))
			}
			server, err := tsigServerID(cmd)
			if err != nil {
				return err
			}
			config, client, err := onlineClient(cmd, options)
			if err != nil {
				return err
			}
			response, err := client.ListTSIGKeyDescriptionsWithResponse(cmd.Context(), server, &api.ListTSIGKeyDescriptionsParams{Limit: limit, Cursor: cursor, NamePrefix: prefix})
			if err != nil {
				return transportFailure("list TSIG keys", err)
			}
			return emitExpected(cmd, config, "list TSIG keys", response, http.StatusOK, response.JSON200)
		},
	}
	addPageFlags(list)
	list.Flags().String("name-prefix", "", "Filter by literal, case-insensitive key-name prefix")

	create := &cobra.Command{
		Use: "create", Short: "Create a described TSIG key and print its secret", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name, err := cmd.Flags().GetString("name")
			if err != nil {
				return invocationFailure(fmt.Errorf("read --name: %w", err))
			}
			if !tsigkey.ValidName(name) {
				return invocationFailure(fmt.Errorf("--name must be dot-separated labels of letters, digits, hyphens, and underscores"))
			}
			description, err := tsigDescriptionFlag(cmd)
			if err != nil {
				return err
			}
			algorithm, err := cmd.Flags().GetString("algorithm")
			if err != nil {
				return invocationFailure(fmt.Errorf("read --algorithm: %w", err))
			}
			apiAlgorithm := api.TSIGKeyAlgorithm(algorithm)
			if !apiAlgorithm.Valid() {
				return invocationFailure(fmt.Errorf("--algorithm must be %s, %s, or %s", api.HmacSha256, api.HmacSha384, api.HmacSha512))
			}
			file, err := cmd.Flags().GetString("secret-file")
			if err != nil {
				return invocationFailure(fmt.Errorf("read --secret-file: %w", err))
			}
			if cmd.Flags().Changed("secret-file") && file == "" {
				return invocationFailure(fmt.Errorf("--secret-file must be non-empty"))
			}
			secret, err := loadTSIGSecret(file)
			if err != nil {
				return invocationFailure(err)
			}
			if secret != nil && len(*secret) > maxTSIGSecret {
				return invocationFailure(fmt.Errorf("TSIG secret must be at most %d characters", maxTSIGSecret))
			}
			server, err := tsigServerID(cmd)
			if err != nil {
				return err
			}
			config, client, err := onlineClient(cmd, options)
			if err != nil {
				return err
			}
			body := api.TSIGKeyCreate{Name: name, Algorithm: &apiAlgorithm, Description: description, Secret: secret}
			response, err := client.CreateDescribedTSIGKeyWithResponse(cmd.Context(), server, body)
			if err != nil {
				return transportFailure("create TSIG key", err)
			}
			return emitExpected(cmd, config, "create TSIG key", response, http.StatusCreated, response.JSON201)
		},
	}
	create.Flags().String("name", "", "DNS key name (required)")
	create.Flags().String("algorithm", string(api.HmacSha256), "TSIG algorithm: hmac-sha256, hmac-sha384, or hmac-sha512")
	create.Flags().String("description", "", "Key description, 1..1024 characters without NUL (required)")
	create.Flags().String("secret-file", "", "Base64 secret file; conflicts with DANS_TSIG_SECRET")

	keys.AddCommand(list, create)
	for _, operation := range []string{"get", "describe", "reveal", "usage", "delete"} {
		command := &cobra.Command{
			Use: operation + " KEY_ID", Short: operation + " a TSIG key", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return runTSIGKeyCommand(cmd, options, args[0], operation)
			},
		}
		switch operation {
		case "describe":
			command.Short = "Set a description or remove an orphaned description"
			command.Flags().String("description", "", "Key description, 1..1024 characters without NUL")
			command.Flags().Bool("remove", false, "Remove an orphaned description (requires --confirm)")
			addConfirmationFlag(command)
		case "delete":
			command.Short = "Delete an unreferenced TSIG key"
			addConfirmationFlag(command)
		case "reveal":
			command.Short = "Explicitly reveal a TSIG secret (audited)"
		case "usage":
			command.Short = "List zones referencing a TSIG key"
		case "get":
			command.Short = "Get a TSIG key without its secret"
		}
		keys.AddCommand(command)
	}
	return keys
}

func runTSIGKeyCommand(cmd *cobra.Command, options Options, key, operation string) error {
	var description string
	var remove bool
	if operation == "delete" {
		if err := requireConfirmation(cmd); err != nil {
			return err
		}
	}
	if operation == "describe" {
		var err error
		remove, err = cmd.Flags().GetBool("remove")
		if err != nil {
			return invocationFailure(fmt.Errorf("read --remove: %w", err))
		}
		if remove {
			if cmd.Flags().Changed("description") {
				return invocationFailure(fmt.Errorf("--remove and --description are mutually exclusive"))
			}
			if err := requireConfirmation(cmd); err != nil {
				return err
			}
		} else {
			description, err = tsigDescriptionFlag(cmd)
			if err != nil {
				return err
			}
		}
	}
	id, err := checkedTSIGKeyID(key)
	if err != nil {
		return err
	}
	server, err := tsigServerID(cmd)
	if err != nil {
		return err
	}
	config, client, err := onlineClient(cmd, options)
	if err != nil {
		return err
	}
	switch operation {
	case "get":
		response, err := client.GetDescribedTSIGKeyWithResponse(cmd.Context(), server, id)
		if err != nil {
			return transportFailure("get TSIG key", err)
		}
		return emitExpected(cmd, config, "get TSIG key", response, http.StatusOK, response.JSON200)
	case "reveal":
		response, err := client.RevealTSIGKeySecretWithResponse(cmd.Context(), server, id)
		if err != nil {
			return transportFailure("reveal TSIG key", err)
		}
		return emitExpected(cmd, config, "reveal TSIG key", response, http.StatusOK, response.JSON200)
	case "usage":
		response, err := client.GetTSIGKeyUsageWithResponse(cmd.Context(), server, id)
		if err != nil {
			return transportFailure("get TSIG key usage", err)
		}
		return emitExpected(cmd, config, "get TSIG key usage", response, http.StatusOK, response.JSON200)
	case "describe":
		if remove {
			response, err := client.DeleteTSIGKeyDescriptionWithResponse(cmd.Context(), server, id)
			if err != nil {
				return transportFailure("remove TSIG key description", err)
			}
			if err := requireStatus("remove TSIG key description", response, http.StatusNoContent); err != nil {
				return err
			}
			return emitSuccess(cmd, config)
		}
		response, err := client.PutTSIGKeyDescriptionWithResponse(cmd.Context(), server, id, api.TSIGKeyDescriptionUpdate{Description: description})
		if err != nil {
			return transportFailure("describe TSIG key", err)
		}
		return emitExpected(cmd, config, "describe TSIG key", response, http.StatusOK, response.JSON200)
	case "delete":
		response, err := client.DeleteDescribedTSIGKeyWithResponse(cmd.Context(), server, id)
		if err != nil {
			return transportFailure("delete TSIG key", err)
		}
		if response.StatusCode() == http.StatusConflict && response.JSON409 != nil {
			zones := make([]string, len(response.JSON409.Zones))
			for i, zone := range response.JSON409.Zones {
				zones[i] = fmt.Sprintf("%q (ID %q)", zone.Name, zone.Id)
			}
			return runtimeFailure(fmt.Errorf("delete TSIG key: key is referenced by zones: %s", strings.Join(zones, ", ")))
		}
		if err := requireStatus("delete TSIG key", response, http.StatusNoContent); err != nil {
			return err
		}
		return emitSuccess(cmd, config)
	default:
		return invocationFailure(fmt.Errorf("unknown TSIG operation"))
	}
}

// tsigServerID accepts only localhost, the one PowerDNS server whose keys
// DANS manages.
func tsigServerID(cmd *cobra.Command) (string, error) {
	server, err := serverID(cmd)
	if err != nil {
		return "", err
	}
	if server != "localhost" {
		return "", invocationFailure(fmt.Errorf("--server must be localhost"))
	}
	return server, nil
}

func tsigDescriptionFlag(cmd *cobra.Command) (string, error) {
	value, err := cmd.Flags().GetString("description")
	if err != nil {
		return "", invocationFailure(fmt.Errorf("read --description: %w", err))
	}
	if !database.ValidTSIGKeyDescription(value) {
		return "", invocationFailure(fmt.Errorf("--description must contain 1..1024 UTF-8 characters and no NUL"))
	}
	return value, nil
}

// checkedTSIGKeyID accepts a key ID as DANS lists it, with either hex case in
// its =XX escapes, or a plain key name, and returns the escaped ID DANS
// reports for that key.
func checkedTSIGKeyID(value string) (string, error) {
	name, err := tsigkey.DecodeID(value)
	if err != nil {
		return "", invocationFailure(fmt.Errorf("invalid TSIG key ID"))
	}
	return tsigkey.EncodeID(name), nil
}

func newZoneTransferKeysCommand(options Options) *cobra.Command {
	keys := &cobra.Command{Use: "transfer-keys", Short: "Manage live outbound transfer keys (operator only)"}
	for _, operation := range []string{"list", "attach", "detach"} {
		use, count := operation+" ZONE_ID KEY_ID", 2
		if operation == "list" {
			use, count = operation+" ZONE_ID", 1
		}
		command := &cobra.Command{
			Use: use, Short: operation + " zone transfer keys", Args: cobra.ExactArgs(count),
			RunE: func(cmd *cobra.Command, args []string) error {
				if operation == "detach" {
					if err := requireConfirmation(cmd); err != nil {
						return err
					}
				}
				zone, err := checkedZoneID(args[0])
				if err != nil {
					return err
				}
				var id string
				if operation != "list" {
					id, err = checkedTSIGKeyID(args[1])
					if err != nil {
						return err
					}
				}
				server, err := tsigServerID(cmd)
				if err != nil {
					return err
				}
				config, client, err := onlineClient(cmd, options)
				if err != nil {
					return err
				}
				switch operation {
				case "list":
					response, err := client.ListZoneTransferKeysWithResponse(cmd.Context(), server, zone)
					if err != nil {
						return transportFailure("list zone transfer keys", err)
					}
					return emitExpected(cmd, config, "list zone transfer keys", response, http.StatusOK, response.JSON200)
				case "attach":
					response, err := client.AttachZoneTransferKeyWithResponse(cmd.Context(), server, zone, id)
					if err != nil {
						return transportFailure("attach zone transfer key", err)
					}
					return emitExpected(cmd, config, "attach zone transfer key", response, http.StatusOK, response.JSON200)
				default:
					response, err := client.DetachZoneTransferKeyWithResponse(cmd.Context(), server, zone, id)
					if err != nil {
						return transportFailure("detach zone transfer key", err)
					}
					return emitExpected(cmd, config, "detach zone transfer key", response, http.StatusOK, response.JSON200)
				}
			},
		}
		if operation == "detach" {
			addConfirmationFlag(command)
		}
		keys.AddCommand(command)
	}
	return keys
}
