# frozen_string_literal: true

module ObjectStore
  module Clients
    # Lifecycle policy checks shared by the transports.
    #
    # @api private
    module PolicyHelpers
      # The counts the servers accept: a whole number in the int32 range.
      KEEP_NEWEST_RANGE = (0..2_147_483_647)
      private_constant :KEEP_NEWEST_RANGE

      private

      # Build the model of a policy about to be added, and refuse one that only
      # the storage provider can apply or whose keep_newest no server accepts.
      #
      # @param policy [Models::LifecyclePolicy, Hash]
      #
      # @return [Models::LifecyclePolicy]
      #
      # @raise [ProviderOnlyPolicyError] if the policy is marked provider_only
      # @raise [InvalidKeepNewestError] if keep_newest is not a whole number in the int32 range
      def writable_policy(policy)
        policy = Models::LifecyclePolicy.new(policy) unless policy.is_a?(Models::LifecyclePolicy)
        raise ObjectStore::ProviderOnlyPolicyError if policy.provider_only

        count = policy.keep_newest
        unless count.nil? || (count.is_a?(Integer) && KEEP_NEWEST_RANGE.cover?(count))
          raise ObjectStore::InvalidKeepNewestError
        end

        policy
      end
    end
  end
end
