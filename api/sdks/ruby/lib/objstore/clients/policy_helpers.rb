# frozen_string_literal: true

module ObjectStore
  module Clients
    # Lifecycle policy checks shared by the transports.
    #
    # @api private
    module PolicyHelpers
      private

      # Build the model of a policy about to be added, and refuse one that only
      # the storage provider can apply.
      #
      # @param policy [Models::LifecyclePolicy, Hash]
      #
      # @return [Models::LifecyclePolicy]
      #
      # @raise [ProviderOnlyPolicyError] if the policy is marked provider_only
      def writable_policy(policy)
        policy = Models::LifecyclePolicy.new(policy) unless policy.is_a?(Models::LifecyclePolicy)
        raise ObjectStore::ProviderOnlyPolicyError if policy.provider_only

        policy
      end
    end
  end
end
