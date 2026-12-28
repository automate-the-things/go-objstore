using System.Text.Json.Serialization;
using ObjStore.SDK.Exceptions;

namespace ObjStore.SDK.Models;

/// <summary>
/// Lifecycle policy for objects
/// </summary>
public class LifecyclePolicy
{
    /// <summary>
    /// Unique identifier for the policy
    /// </summary>
    [JsonPropertyName("id")]
    public string Id { get; set; } = string.Empty;

    /// <summary>
    /// Prefix of objects to which the policy applies
    /// </summary>
    [JsonPropertyName("prefix")]
    public string Prefix { get; set; } = string.Empty;

    /// <summary>
    /// Retention duration in seconds
    /// </summary>
    [JsonPropertyName("retention_seconds")]
    public long RetentionSeconds { get; set; }

    /// <summary>
    /// Action to take after retention period ("delete" or "archive")
    /// </summary>
    [JsonPropertyName("action")]
    public string Action { get; set; } = string.Empty;

    /// <summary>
    /// Destination backend type for archive action
    /// </summary>
    [JsonPropertyName("destination_type")]
    public string? DestinationType { get; set; }

    /// <summary>
    /// Destination backend settings for archive action
    /// </summary>
    [JsonPropertyName("destination_settings")]
    public Dictionary<string, string>? DestinationSettings { get; set; }

    /// <summary>
    /// Set by GetPoliciesAsync on a policy that does not state its rule in full, for example one
    /// with a tag or size filter. Only the storage provider can apply it. AddPolicyAsync refuses
    /// such a policy with a <see cref="ValidationException"/>.
    /// </summary>
    [JsonPropertyName("provider_only")]
    [JsonIgnore(Condition = JsonIgnoreCondition.WhenWritingDefault)]
    public bool ProviderOnly { get; set; }

    /// <summary>
    /// Refuses a policy that only the storage provider can apply: the new rule would match more
    /// objects.
    /// </summary>
    internal void ThrowIfProviderOnly()
    {
        if (ProviderOnly)
            throw new ValidationException("only the storage provider can apply this lifecycle policy");
    }
}

/// <summary>
/// The server's answer to a request for the lifecycle policies
/// </summary>
internal sealed class LifecyclePolicyListing
{
    /// <summary>
    /// The listed policies
    /// </summary>
    [JsonPropertyName("policies")]
    public List<LifecyclePolicy>? Policies { get; set; }
}
