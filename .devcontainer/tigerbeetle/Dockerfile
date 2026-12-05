FROM ghcr.io/tigerbeetle/tigerbeetle:0.17.9

# Clear the inherited ENTRYPOINT
ENTRYPOINT []

RUN mkdir -p /data
VOLUME /data

COPY start.sh /start.sh
RUN sed -i 's/\r$//' /start.sh && chmod +x /start.sh

EXPOSE 3000
CMD ["/start.sh"]
