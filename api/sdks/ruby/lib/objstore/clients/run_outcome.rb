# frozen_string_literal: true

module ObjectStore
  module Clients
    # Shared reading of the outcome a server reports for a policy run, so the
    # transports cannot drift apart.
    #
    # @api private
    module RunOutcome
      private

      # Report whether a lifecycle or replication run succeeded. The success
      # field decides. An older server leaves it out, and its answer counts as a
      # success. A run with failed actions, failed objects or errors is never a
      # success: a Unix replication answer lists them itself, and the answers of
      # the other transports list them in their result.
      def run_succeeded?(answer)
        result = answer["result"] || {}
        counts = [answer["failed_actions"], answer["objects_failed"], result["failed"]]
        errors = [answer["errors"], result["errors"]]

        answer["success"] != false && counts.none? { |count| count.to_i.positive? } &&
          errors.all? { |list| Array(list).empty? }
      end
    end
  end
end
