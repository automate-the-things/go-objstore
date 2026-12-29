using System.Text.Json;
using System.Text.Json.Nodes;

namespace ObjStore.SDK.Internal;

/// <summary>
/// Shared JSON parsing helpers for the transports with JSON answers.
/// </summary>
internal static class JsonHelpers
{
    /// <summary>
    /// Parses a JSON object node into a string/string dictionary of custom
    /// metadata. Returns null when the node is absent, not an object, or empty.
    /// </summary>
    /// <param name="node">The JSON node holding the custom metadata map</param>
    internal static Dictionary<string, string>? ParseCustomMap(JsonNode? node)
    {
        if (node is not JsonObject obj)
            return null;

        var dict = new Dictionary<string, string>();
        foreach (var kvp in obj)
        {
            if (kvp.Value != null)
                dict[kvp.Key] = kvp.Value.GetValue<string>();
        }

        return dict.Count > 0 ? dict : null;
    }

    /// <summary>
    /// Reports whether a policy run succeeded. The success field of the answer
    /// decides, and a run with failed actions is a failure. An older server
    /// leaves the fields out, and its answer counts as a success.
    /// </summary>
    /// <param name="success">The success field, undefined when it is absent</param>
    /// <param name="failedActions">The failed_actions field, undefined when it is absent</param>
    internal static bool RunSucceeded(JsonElement success, JsonElement failedActions) =>
        success.ValueKind != JsonValueKind.False
        && !(failedActions.ValueKind == JsonValueKind.Number && failedActions.GetDouble() > 0);

    /// <summary>
    /// Reports whether a policy run succeeded, from the whole JSON-RPC answer.
    /// </summary>
    /// <param name="answer">The JSON object the server returned for the run</param>
    internal static bool RunSucceeded(JsonNode answer) =>
        RunSucceeded(ToElement(answer["success"]), ToElement(answer["failed_actions"]));

    private static JsonElement ToElement(JsonNode? node) =>
        node?.GetValue<JsonElement>() ?? default;
}
