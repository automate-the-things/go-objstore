// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package main

import (
	"fmt"
	"io"
	"os"
	"time"

	enclave "github.com/jeremyhahn/go-enclave"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jeremyhahn/go-objstore/pkg/cli"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var (
	cfgFile      string
	viperConfig  *viper.Viper
	globalConfig *cli.Config
)

func main() {
	// os.Exit skips deferred calls, so the exit code is computed by run, which
	// zeroizes the backend credentials before returning on every path.
	os.Exit(run(rootCmd.Execute, func() error { return globalConfig.Destroy() }, os.Stderr))
}

// run executes the command, then destroys the locked-memory backend
// credentials. It returns the process exit code: 1 when the command failed or
// when the credentials could not be destroyed, so a failed zeroization is
// never reported as success.
func run(execute, destroy func() error, stderr io.Writer) int {
	code := 0
	if err := execute(); err != nil {
		fmt.Fprintln(stderr, err)
		code = 1
	}
	if err := destroy(); err != nil {
		fmt.Fprintf(stderr, "failed to destroy backend credentials: %v\n", err)
		code = 1
	}
	return code
}

var rootCmd = &cobra.Command{
	Use:   "objstore",
	Short: "A CLI tool for managing object storage",
	Long: `objstore is a CLI tool for managing object storage across multiple backends.

Supported Storage Backends:
  - local      : Local filesystem storage
  - s3         : AWS S3
  - gcs        : Google Cloud Storage
  - azure      : Azure Blob Storage

Archive Backends (for archiving to separate storage):
  - local        : Local filesystem (for archiving to different directory/mount)
  - glacier      : AWS Glacier (archive-only, not for direct storage)
  - azurearchive : Azure Archive Tier (archive-only, not for direct storage)

Configuration can be provided via:
  - Command-line flags (highest priority)
  - Environment variables (OBJECTSTORE_*)
  - Configuration file (~/.objstore.yaml or ./objstore.yaml)
  - Default values (lowest priority)`,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		// Initialize viper configuration
		var err error
		viperConfig, err = cli.InitConfig(cfgFile)
		if err != nil {
			return err
		}

		// Bind flags to viper
		if err := viperConfig.BindPFlags(cmd.Flags()); err != nil {
			return fmt.Errorf("failed to bind flags: %w", err)
		}

		// Get the configuration, holding the backend credentials in locked,
		// zeroized memory rather than in plain strings.
		globalConfig, err = cli.GetConfigProtected(viperConfig)
		if err != nil {
			return err
		}

		return nil
	},
}

var putCmd = &cobra.Command{
	Use:   "put <source-file> <destination-key>",
	Short: "Upload a file to object storage",
	Long: `Upload a file to the object storage backend with the specified key.
Use '-' as the source-file to read from stdin.
You can also set metadata using flags: --content-type, --content-encoding, --custom.`,
	Example: `  objstore put file.txt myfile.txt                                    # Upload local file
  objstore put file.txt prefix/myfile.txt                             # Upload with prefix/path
  cat file.txt | objstore put - myfile.txt                            # Upload from stdin
  objstore put file.txt myfile.txt --content-type application/json    # Upload with content type
  objstore put file.txt myfile.txt --custom author=me,version=1.0     # Upload with custom metadata`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		filePath := args[0]
		key := args[1]

		// Get metadata flags
		contentType, _ := cmd.Flags().GetString("content-type")         //nolint:errcheck // flags are validated by cobra
		contentEncoding, _ := cmd.Flags().GetString("content-encoding") //nolint:errcheck // flags are validated by cobra
		customFields, _ := cmd.Flags().GetStringToString("custom")      //nolint:errcheck // flags are validated by cobra

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		if err := ctx.PutCommandWithMetadata(key, filePath, contentType, contentEncoding, customFields); err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		// Format success message based on input source
		var message string
		if filePath == "" || filePath == "-" {
			message = fmt.Sprintf("Successfully uploaded data from stdin as '%s'", key)
		} else {
			message = fmt.Sprintf("Successfully uploaded '%s' as '%s'", filePath, key)
		}

		result := &cli.OperationResult{
			Success: true,
			Message: message,
		}
		fmt.Print(cli.FormatOperationResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var getCmd = &cobra.Command{
	Use:   "get <key> [output-file]",
	Short: "Download a file from object storage or get its metadata",
	Long: `Download a file from the object storage backend or retrieve its metadata.
If output-file is not specified or is '-', the content will be written to stdout.
Use --metadata flag to retrieve only metadata instead of the file content.`,
	Example: `  objstore get myfile.txt                        # Download to stdout
  objstore get myfile.txt downloaded.txt         # Download to file
  objstore get logs/2024/app.log -               # Download to stdout explicitly
  objstore get myfile.txt --metadata             # Get metadata only
  objstore get myfile.txt --metadata -o json     # Get metadata as JSON`,
	Args: cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		key := args[0]
		metadataOnly, _ := cmd.Flags().GetBool("metadata") //nolint:errcheck // flags are validated by cobra

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		// If --metadata flag is set, return metadata only
		if metadataOnly {
			metadata, err := ctx.GetMetadataCommand(key)
			if err != nil {
				fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
				return err
			}
			fmt.Print(cli.FormatMetadataResult(metadata, cli.OutputFormat(globalConfig.OutputFormat)))
			return nil
		}

		// Otherwise, download the file
		outputPath := ""
		if len(args) > 1 {
			outputPath = args[1]
		}

		if err := ctx.GetCommand(key, outputPath); err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		// Only print success message if not writing to stdout
		if outputPath != "" && outputPath != "-" {
			result := &cli.OperationResult{
				Success: true,
				Message: fmt.Sprintf("Successfully downloaded '%s' to '%s'", key, outputPath),
			}
			fmt.Print(cli.FormatOperationResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		}
		return nil
	},
}

var deleteCmd = &cobra.Command{
	Use:   "delete <key>",
	Short: "Delete an object from storage",
	Long:  `Delete an object from the object storage backend.`,
	Example: `  objstore delete myfile.txt                     # Delete a file
  objstore delete logs/2024/app.log              # Delete file with prefix
  objstore delete temp/                          # Delete a specific key (not recursive)`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		key := args[0]

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		if err := ctx.DeleteCommand(key); err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		result := &cli.OperationResult{
			Success: true,
			Message: fmt.Sprintf("Successfully deleted '%s'", key),
		}
		fmt.Print(cli.FormatOperationResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var listCmd = &cobra.Command{
	Use:   "list [prefix]",
	Short: "List objects in storage",
	Long:  `List all objects in the object storage backend, optionally filtered by prefix.`,
	Example: `  objstore list                                  # List all objects
  objstore list logs/                            # List objects with 'logs/' prefix
  objstore list logs/2024/                       # List objects in logs/2024/
  objstore list -o json                          # List all objects as JSON
  objstore list logs/ -o table                   # List with table format`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		prefix := ""
		if len(args) > 0 {
			prefix = args[0]
		}

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		objects, err := ctx.ListCommand(prefix)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		fmt.Print(cli.FormatListResult(objects, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var existsCmd = &cobra.Command{
	Use:   "exists <key>",
	Short: "Check if an object exists",
	Long: `Check if an object exists in the object storage backend.
Returns exit code 0 if the object exists, 1 if it does not.`,
	Example: `  objstore exists myfile.txt                     # Check if file exists
  objstore exists logs/2024/app.log              # Check with prefix
  if objstore exists myfile.txt; then            # Use in shell script
    echo "File exists"
  fi`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		key := args[0]

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		exists, err := ctx.ExistsCommand(key)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		fmt.Print(cli.FormatExistsResult(key, exists, cli.OutputFormat(globalConfig.OutputFormat)))

		// Return non-zero exit code if object doesn't exist
		if !exists {
			os.Exit(1)
		}
		return nil
	},
}

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Show current configuration",
	Long:  `Display the current configuration settings, including backend and output format.`,
	Example: `  objstore config                                # Show current config
  objstore config -o json                        # Show config as JSON
  objstore --backend s3 --backend-bucket mybucket config  # Preview config`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		// For config command, we don't need to create storage backend
		// Just display the configuration
		fmt.Print(cli.DisplayConfig(globalConfig, globalConfig.OutputFormat))
		return nil
	},
}

var archiveCmd = &cobra.Command{
	Use:   "archive <key> <destination-backend>",
	Short: "Archive an object to archival storage",
	Long: `Archive an object to archival storage (local, glacier, azurearchive).
This copies the object to long-term archival storage.

For local archiver, use --destination-path to specify the archive directory.
This allows archiving to a different mount point (e.g., NFS backup server).`,
	Example: `  objstore archive logs/old.log local --destination-path /mnt/backup        # Archive to local backup mount
  objstore archive data.zip local --destination-path /mnt/nfs/backups       # Archive to NFS mount
  objstore archive logs/old.log glacier                                     # Archive to AWS Glacier
  objstore archive backups/2023.tar azurearchive                            # Archive to Azure Archive
  objstore --backend s3 archive old-data.zip glacier                        # From S3 to Glacier`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		key := args[0]
		destinationBackend := args[1]

		// Get destination-specific settings from flags
		destinationSettings := make(map[string]string)

		if destPath, _ := cmd.Flags().GetString("destination-path"); destPath != "" { //nolint:errcheck // Optional flag, error can be safely ignored
			destinationSettings["path"] = destPath
		}
		if destBucket, _ := cmd.Flags().GetString("destination-bucket"); destBucket != "" { //nolint:errcheck // Optional flag, error can be safely ignored
			destinationSettings["bucket"] = destBucket
		}
		if destRegion, _ := cmd.Flags().GetString("destination-region"); destRegion != "" { //nolint:errcheck // Optional flag, error can be safely ignored
			destinationSettings["region"] = destRegion
		}
		if destKey, _ := cmd.Flags().GetString("destination-key"); destKey != "" { //nolint:errcheck // Optional flag, error can be safely ignored
			destinationSettings["access_key_id"] = destKey
		}
		if destSecret, _ := cmd.Flags().GetString("destination-secret"); destSecret != "" { //nolint:errcheck // Optional flag, error can be safely ignored
			destinationSettings["secret_access_key"] = destSecret
		}
		if destURL, _ := cmd.Flags().GetString("destination-url"); destURL != "" { //nolint:errcheck // Optional flag, error can be safely ignored
			destinationSettings["endpoint"] = destURL
		}

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		if err := ctx.ArchiveCommandWithSettings(key, destinationBackend, destinationSettings); err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		result := &cli.OperationResult{
			Success: true,
			Message: fmt.Sprintf("Successfully archived '%s' to %s", key, destinationBackend),
		}
		fmt.Print(cli.FormatOperationResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

// Policy command group
var policyCmd = &cobra.Command{
	Use:   "policy",
	Short: "Manage lifecycle policies",
	Long: `Manage lifecycle policies for automatic object lifecycle management.

Lifecycle policies allow you to automatically delete or archive objects after a specified retention period.`,
	Example: `  objstore policy add cleanup-old-logs logs/ 30 delete    # Delete logs after 30 days
  objstore policy add archive-backups backups/ 90 archive # Archive backups after 90 days
  objstore policy list                                     # List all policies
  objstore policy remove cleanup-old-logs                  # Remove a policy`,
}

var policyAddCmd = &cobra.Command{
	Use:   "add <id> <prefix> <retention-days> <action>",
	Short: "Add a lifecycle policy",
	Long: `Add a lifecycle policy to automatically manage objects.

The policy will apply to all objects matching the specified prefix.
After the retention period (in days), objects will be either deleted or archived.

Actions:
  delete  - Permanently delete objects after retention period
  archive - Move objects to archival storage after retention period`,
	Example: `  objstore policy add cleanup-old-logs logs/ 30 delete           # Delete logs after 30 days
  objstore policy add archive-reports reports/ 365 archive       # Archive reports after 1 year
  objstore policy add temp-cleanup temp/ 1 delete                # Delete temp files after 1 day
  objstore policy add monthly-archive data/monthly/ 90 archive   # Archive monthly data after 90 days`,
	Args: cobra.ExactArgs(4),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]
		prefix := args[1]
		retentionDays := args[2]
		action := args[3]

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		if err := ctx.AddPolicyCommand(id, prefix, retentionDays, action); err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		result := &cli.OperationResult{
			Success: true,
			Message: fmt.Sprintf("Successfully added policy '%s'", id),
		}
		fmt.Print(cli.FormatOperationResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var policyRemoveCmd = &cobra.Command{
	Use:   "remove <id>",
	Short: "Remove a lifecycle policy",
	Long: `Remove a lifecycle policy by ID.

This stops the policy from being applied to new objects. Existing objects are not affected.`,
	Example: `  objstore policy remove cleanup-old-logs        # Remove policy by ID
  objstore policy remove temp-cleanup            # Remove temp cleanup policy`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		if err := ctx.RemovePolicyCommand(id); err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		result := &cli.OperationResult{
			Success: true,
			Message: fmt.Sprintf("Successfully removed policy '%s'", id),
		}
		fmt.Print(cli.FormatOperationResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var policyListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all lifecycle policies",
	Long: `List all configured lifecycle policies.

Shows all active policies with their IDs, prefixes, retention periods, and actions.`,
	Example: `  objstore policy list                           # List all policies
  objstore policy list -o json                   # List policies as JSON
  objstore policy list -o table                  # List policies in table format`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		policies, err := ctx.ListPoliciesCommand()
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		fmt.Print(cli.FormatPoliciesResult(policies, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var policyApplyCmd = &cobra.Command{
	Use:   "apply",
	Short: "Execute all lifecycle policies",
	Long: `Execute all configured lifecycle policies now.

This scans all objects and applies deletion or archival actions based on configured retention periods.
Use this command in cron jobs for scheduled policy execution.`,
	Example: `  objstore policy apply                          # Apply all policies
  objstore policy apply --server http://localhost:8080  # Apply policies on remote server
  # Cron job example (daily at 2 AM):
  # 0 2 * * * /usr/local/bin/objstore policy apply`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		if err := ctx.ApplyPoliciesCommand(); err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		result := &cli.OperationResult{
			Success: true,
			Message: "Successfully applied all lifecycle policies",
		}
		fmt.Print(cli.FormatOperationResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var healthCmd = &cobra.Command{
	Use:   "health",
	Short: "Check health status",
	Long: `Check the health status of the object storage backend.

Returns the backend status, version, and configuration information.`,
	Example: `  objstore health                                # Check health status
  objstore health -o json                        # Get health status as JSON
  objstore --backend s3 health                   # Check S3 backend health`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		health, err := ctx.HealthCommand()
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		fmt.Print(cli.FormatHealthResult(health, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

// Replication command group
var replicationCmd = &cobra.Command{
	Use:   "replication",
	Short: "Manage replication policies",
	Long: `Manage replication policies for cross-backend data synchronization.

Replication policies enable automatic copying of objects between storage backends
(e.g., from local to S3, or from S3 to another S3 bucket).`,
	Example: `  objstore replication add my-policy local s3 --interval 1h     # Replicate local to S3 hourly
  objstore replication list                                      # List all policies
  objstore replication trigger my-policy                         # Trigger sync now
  objstore replication status my-policy                          # Check sync status`,
}

var replicationAddCmd = &cobra.Command{
	Use:   "add <id> <source-backend> <destination-backend>",
	Short: "Add a replication policy",
	Long: `Add a replication policy to automatically replicate objects between backends.

Source and destination backends can be: local, s3, gcs, azure.
Use --source-* and --dest-* flags to configure backend-specific settings.`,
	Example: `  objstore replication add backup-to-s3 local s3 --dest-bucket my-bucket --interval 1h
  objstore replication add mirror local s3 --source-bucket src --dest-bucket dst
  objstore replication add logs-archive local glacier --prefix logs/ --interval 24h`,
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]
		sourceBackend := args[1]
		destBackend := args[2]

		// Get settings from flags
		sourceSettings := make(map[string]string)
		destSettings := make(map[string]string)

		if v, _ := cmd.Flags().GetString("source-bucket"); v != "" { //nolint:errcheck
			sourceSettings["bucket"] = v
		}
		if v, _ := cmd.Flags().GetString("source-region"); v != "" { //nolint:errcheck
			sourceSettings["region"] = v
		}
		if v, _ := cmd.Flags().GetString("source-path"); v != "" { //nolint:errcheck
			sourceSettings["path"] = v
		}
		if v, _ := cmd.Flags().GetString("dest-bucket"); v != "" { //nolint:errcheck
			destSettings["bucket"] = v
		}
		if v, _ := cmd.Flags().GetString("dest-region"); v != "" { //nolint:errcheck
			destSettings["region"] = v
		}
		if v, _ := cmd.Flags().GetString("dest-path"); v != "" { //nolint:errcheck
			destSettings["path"] = v
		}

		prefix, _ := cmd.Flags().GetString("prefix")          //nolint:errcheck
		intervalStr, _ := cmd.Flags().GetString("interval")   //nolint:errcheck
		mode, _ := cmd.Flags().GetString("mode")              //nolint:errcheck
		backendKey, _ := cmd.Flags().GetString("backend-key") //nolint:errcheck
		sourceDEK, _ := cmd.Flags().GetString("source-dek")   //nolint:errcheck
		destDEK, _ := cmd.Flags().GetString("dest-dek")       //nolint:errcheck

		// Parse interval
		interval, err := time.ParseDuration(intervalStr)
		if err != nil {
			return fmt.Errorf("invalid interval: %w", err)
		}

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		if err := ctx.AddReplicationPolicyCommand(
			id, sourceBackend, destBackend,
			sourceSettings, destSettings,
			prefix, interval, mode,
			backendKey, sourceDEK, destDEK,
		); err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		result := &cli.OperationResult{
			Success: true,
			Message: fmt.Sprintf("Successfully added replication policy '%s'", id),
		}
		fmt.Print(cli.FormatOperationResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var replicationRemoveCmd = &cobra.Command{
	Use:     "remove <id>",
	Short:   "Remove a replication policy",
	Long:    `Remove a replication policy by ID. This stops automatic replication for this policy.`,
	Example: `  objstore replication remove backup-to-s3       # Remove policy by ID`,
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		if err := ctx.RemoveReplicationPolicyCommand(id); err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		result := &cli.OperationResult{
			Success: true,
			Message: fmt.Sprintf("Successfully removed replication policy '%s'", id),
		}
		fmt.Print(cli.FormatOperationResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var replicationListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all replication policies",
	Long:  `List all configured replication policies with their settings and status.`,
	Example: `  objstore replication list                      # List all policies
  objstore replication list -o json              # List as JSON
  objstore replication list -o table             # List as table`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		policies, err := ctx.ListReplicationPoliciesCommand()
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		fmt.Print(cli.FormatReplicationPoliciesResult(policies, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var replicationGetCmd = &cobra.Command{
	Use:   "get <id>",
	Short: "Get a specific replication policy",
	Long:  `Retrieve details of a specific replication policy by ID.`,
	Example: `  objstore replication get backup-to-s3          # Get policy details
  objstore replication get backup-to-s3 -o json  # Get as JSON`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		policy, err := ctx.GetReplicationPolicyCommand(id)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		// Format single policy
		fmt.Print(cli.FormatReplicationPoliciesResult([]common.ReplicationPolicy{*policy}, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var replicationTriggerCmd = &cobra.Command{
	Use:   "trigger [policy-id]",
	Short: "Trigger replication sync",
	Long: `Manually trigger replication synchronization.

If no policy ID is specified, all policies are synced.`,
	Example: `  objstore replication trigger                    # Sync all policies
  objstore replication trigger backup-to-s3      # Sync specific policy`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		policyID := ""
		if len(args) > 0 {
			policyID = args[0]
		}

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		result, err := ctx.TriggerReplicationCommand(policyID)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		fmt.Print(cli.FormatSyncResult(result, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

var replicationStatusCmd = &cobra.Command{
	Use:   "status <policy-id>",
	Short: "Get replication status for a policy",
	Long:  `Retrieve status and metrics for a specific replication policy.`,
	Example: `  objstore replication status backup-to-s3       # Get sync status
  objstore replication status backup-to-s3 -o json  # Get as JSON`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		policyID := args[0]

		ctx, err := cli.NewCommandContext(globalConfig)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}
		defer func() { _ = ctx.Close() }()

		status, err := ctx.GetReplicationStatusCommand(policyID)
		if err != nil {
			fmt.Fprintln(os.Stderr, cli.FormatError(err, cli.OutputFormat(globalConfig.OutputFormat)))
			return err
		}

		fmt.Print(cli.FormatReplicationStatus(status, cli.OutputFormat(globalConfig.OutputFormat)))
		return nil
	},
}

// hardenProcess is enclave.HardenProcess, but in a test of a refusal.
var hardenProcess = enclave.HardenProcess

var s3keysCmd = &cobra.Command{
	Use:   "s3keys",
	Short: "Manage the key file of the S3 API",
	Long: `Manage the key file that holds the access keys of the S3 API.

Every secret in the file is encrypted under a passphrase. The passphrase is read
from a file, never from an argument or the environment. The key file and the
passphrase file are regular files of the user who runs the command, with no
access for the group or others (mode 0600).

The commands work on local files. They open no storage backend, and --server
does not apply to them.`,
	Example: `  objstore s3keys init --key-file s3-keys.json --passphrase-file s3-passphrase   # Create the key file
  objstore s3keys add --key-file s3-keys.json --passphrase-file s3-passphrase    # Add an access key
  objstore s3keys list --key-file s3-keys.json --passphrase-file s3-passphrase   # List the access key IDs
  objstore s3keys remove <access-key-id> --key-file s3-keys.json --passphrase-file s3-passphrase   # Remove an access key`,
}

var s3keysInitCmd = &cobra.Command{
	Use:   "init",
	Short: "Create a key file with no access key",
	Long: `Create a key file with no access key, mode 0600. An existing file is left as it
is.`,
	Example: `  objstore s3keys init --key-file s3-keys.json --passphrase-file s3-passphrase`,
	Args:    cobra.ExactArgs(0),
	RunE: runS3Keys(func(cmd *cobra.Command, _ []string, keyFile, passphraseFile string, format cli.OutputFormat) error {
		if err := cli.InitS3KeysCommand(cmd.Context(), keyFile, passphraseFile); err != nil {
			return err
		}
		printS3KeysResult(cmd, fmt.Sprintf("Successfully created key file '%s'", keyFile), format)
		return nil
	}),
}

var s3keysAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Add a new access key and show its secret once",
	Long: `Make a new access key, add it to the key file and show its ID and its secret.
The secret is not shown again.`,
	Example: `  objstore s3keys add --key-file s3-keys.json --passphrase-file s3-passphrase`,
	Args:    cobra.ExactArgs(0),
	RunE: runS3Keys(func(cmd *cobra.Command, _ []string, keyFile, passphraseFile string, format cli.OutputFormat) error {
		return cli.AddS3KeyCommand(cmd.Context(), cmd.OutOrStdout(), keyFile, passphraseFile, format)
	}),
}

var s3keysRemoveCmd = &cobra.Command{
	Use:   "remove <access-key-id>",
	Short: "Remove an access key",
	Long: `Remove an access key from the key file. The passphrase must be the one of the
key file.`,
	Example: `  objstore s3keys remove <access-key-id> --key-file s3-keys.json --passphrase-file s3-passphrase`,
	Args:    cobra.ExactArgs(1),
	RunE: runS3Keys(func(cmd *cobra.Command, args []string, keyFile, passphraseFile string, format cli.OutputFormat) error {
		if err := cli.RemoveS3KeyCommand(cmd.Context(), keyFile, passphraseFile, args[0]); err != nil {
			return err
		}
		printS3KeysResult(cmd, fmt.Sprintf("Successfully removed access key '%s'", args[0]), format)
		return nil
	}),
}

var s3keysListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the access key IDs",
	Long: `List the IDs of the access keys in the key file, never a secret. The passphrase
must be the one of the key file.`,
	Example: `  objstore s3keys list --key-file s3-keys.json --passphrase-file s3-passphrase`,
	Args:    cobra.ExactArgs(0),
	RunE: runS3Keys(func(cmd *cobra.Command, _ []string, keyFile, passphraseFile string, format cli.OutputFormat) error {
		ids, err := cli.ListS3KeysCommand(cmd.Context(), keyFile, passphraseFile)
		if err != nil {
			return err
		}
		_, err = fmt.Fprint(cmd.OutOrStdout(), cli.FormatS3KeysResult(ids, format))
		return err
	}),
}

// runS3Keys returns the RunE of an s3keys command. It hardens the process
// before command opens a file, and refuses to go on when that fails.
func runS3Keys(
	command func(cmd *cobra.Command, args []string, keyFile, passphraseFile string, format cli.OutputFormat) error,
) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		format := cli.OutputFormat(globalConfig.OutputFormat)
		keyFile, err := cmd.Flags().GetString("key-file")
		if err != nil {
			return err
		}
		passphraseFile, err := cmd.Flags().GetString("passphrase-file")
		if err != nil {
			return err
		}
		if _, err = hardenProcess(); err != nil {
			err = fmt.Errorf("harden the process: %w", err)
		} else {
			err = command(cmd, args, keyFile, passphraseFile, format)
		}
		if err != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), cli.FormatError(err, format))
		}
		return err
	}
}

func printS3KeysResult(cmd *cobra.Command, message string, format cli.OutputFormat) {
	result := &cli.OperationResult{Success: true, Message: message}
	fmt.Fprint(cmd.OutOrStdout(), cli.FormatOperationResult(result, format))
}

func init() {
	// Set custom usage template to always show examples (even on errors)
	cobra.AddTemplateFunc("hasExamples", func(cmd *cobra.Command) bool {
		return len(cmd.Example) > 0
	})

	usageTemplate := `Usage:{{if .Runnable}}
  {{.UseLine}}{{end}}{{if .HasAvailableSubCommands}}
  {{.CommandPath}} [command]{{end}}{{if gt (len .Aliases) 0}}

Aliases:
  {{.NameAndAliases}}{{end}}{{if .HasExample}}

Examples:
{{.Example}}{{end}}{{if .HasAvailableSubCommands}}{{$cmds := .Commands}}{{if eq (len .Groups) 0}}

Available Commands:{{range $cmds}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{else}}{{range $group := .Groups}}

{{.Title}}{{range $cmds}}{{if (and (eq .GroupID $group.ID) (or .IsAvailableCommand (eq .Name "help")))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{if not .AllChildCommandsHaveGroup}}

Additional Commands:{{range $cmds}}{{if (and (eq .GroupID "") (or .IsAvailableCommand (eq .Name "help")))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

Flags:
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

Global Flags:
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasHelpSubCommands}}

Additional help topics:{{range .Commands}}{{if .IsAdditionalHelpTopicCommand}}
  {{rpad .CommandPath .CommandPathPadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableSubCommands}}

Use "{{.CommandPath}} [command] --help" for more information about a command.{{end}}
`

	// Apply template to all commands
	rootCmd.SetUsageTemplate(usageTemplate)

	// Global flags
	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default is $HOME/.objstore.yaml)")
	rootCmd.PersistentFlags().String("server", "", "server URL for remote operations (e.g., http://localhost:8080)")
	rootCmd.PersistentFlags().String("server-protocol", "rest", "server protocol: rest, grpc, or quic")
	rootCmd.PersistentFlags().String("backend", "local", "storage backend (local, s3, gcs, azure)")
	rootCmd.PersistentFlags().String("backend-path", "./storage", "path for local backend")
	rootCmd.PersistentFlags().String("backend-bucket", "", "bucket name for cloud backends")
	rootCmd.PersistentFlags().String("backend-region", "", "region for cloud backends")
	rootCmd.PersistentFlags().String("backend-key", "", "access key for cloud backends")
	rootCmd.PersistentFlags().String("backend-secret", "", "secret key for cloud backends")
	rootCmd.PersistentFlags().String("backend-url", "", "custom endpoint URL for cloud backends")
	rootCmd.PersistentFlags().StringP("output-format", "o", "text", "output format (text, json, table)")

	// get command flags
	getCmd.Flags().Bool("metadata", false, "retrieve only metadata (not file content)")

	// put command flags for metadata
	putCmd.Flags().String("content-type", "", "content type for the object")
	putCmd.Flags().String("content-encoding", "", "content encoding for the object")
	putCmd.Flags().StringToString("custom", map[string]string{}, "custom metadata fields (key=value pairs)")

	// archive command flags for destination settings
	archiveCmd.Flags().String("destination-path", "", "path for local archiver (e.g., /mnt/backup)")
	archiveCmd.Flags().String("destination-bucket", "", "bucket name for cloud archivers")
	archiveCmd.Flags().String("destination-region", "", "region for cloud archivers")
	archiveCmd.Flags().String("destination-key", "", "access key for cloud archivers")
	archiveCmd.Flags().String("destination-secret", "", "secret key for cloud archivers")
	archiveCmd.Flags().String("destination-url", "", "custom endpoint URL for cloud archivers")

	// Add policy subcommands
	policyCmd.AddCommand(policyAddCmd)
	policyCmd.AddCommand(policyListCmd)
	policyCmd.AddCommand(policyRemoveCmd)
	policyCmd.AddCommand(policyApplyCmd)

	// Replication add command flags
	replicationAddCmd.Flags().String("source-bucket", "", "source bucket name")
	replicationAddCmd.Flags().String("source-region", "", "source region")
	replicationAddCmd.Flags().String("source-path", "", "source path for local backend")
	replicationAddCmd.Flags().String("dest-bucket", "", "destination bucket name")
	replicationAddCmd.Flags().String("dest-region", "", "destination region")
	replicationAddCmd.Flags().String("dest-path", "", "destination path for local backend")
	replicationAddCmd.Flags().String("prefix", "", "key prefix filter for replication")
	replicationAddCmd.Flags().String("interval", "1h", "check interval (e.g., 30m, 1h, 24h)")
	replicationAddCmd.Flags().String("mode", "transparent", "replication mode: transparent or opaque")
	replicationAddCmd.Flags().String("backend-key", "", "encryption key for backend storage")
	replicationAddCmd.Flags().String("source-dek", "", "data encryption key for source")
	replicationAddCmd.Flags().String("dest-dek", "", "data encryption key for destination")

	// Add replication subcommands
	replicationCmd.AddCommand(replicationAddCmd)
	replicationCmd.AddCommand(replicationRemoveCmd)
	replicationCmd.AddCommand(replicationListCmd)
	replicationCmd.AddCommand(replicationGetCmd)
	replicationCmd.AddCommand(replicationTriggerCmd)
	replicationCmd.AddCommand(replicationStatusCmd)

	// S3 key file command flags
	s3keysCmd.PersistentFlags().String("key-file", "", "key file of the S3 API")
	_ = s3keysCmd.MarkPersistentFlagRequired("key-file")
	s3keysCmd.PersistentFlags().String("passphrase-file", "", "file that holds the passphrase of the key file")
	_ = s3keysCmd.MarkPersistentFlagRequired("passphrase-file")

	// Add S3 key file subcommands
	s3keysCmd.AddCommand(s3keysInitCmd)
	s3keysCmd.AddCommand(s3keysAddCmd)
	s3keysCmd.AddCommand(s3keysRemoveCmd)
	s3keysCmd.AddCommand(s3keysListCmd)

	// Add commands to root
	rootCmd.AddCommand(putCmd)
	rootCmd.AddCommand(getCmd)
	rootCmd.AddCommand(deleteCmd)
	rootCmd.AddCommand(listCmd)
	rootCmd.AddCommand(existsCmd)
	rootCmd.AddCommand(configCmd)
	rootCmd.AddCommand(archiveCmd)
	rootCmd.AddCommand(policyCmd)
	rootCmd.AddCommand(replicationCmd)
	rootCmd.AddCommand(s3keysCmd)
	rootCmd.AddCommand(healthCmd)

	// Apply usage template to all commands to ensure examples always show
	for _, cmd := range rootCmd.Commands() {
		cmd.SetUsageTemplate(usageTemplate)
		// Also apply to subcommands
		for _, subCmd := range cmd.Commands() {
			subCmd.SetUsageTemplate(usageTemplate)
		}
	}
}
